package wallets

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"

	"github.com/dv-net/dv-processing/internal/models"
	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/signer/signerpb"
	"github.com/dv-net/dv-processing/internal/store"
	"github.com/dv-net/dv-processing/internal/store/repos"
	"github.com/dv-net/dv-processing/internal/store/repos/repo_wallets"
	"github.com/dv-net/dv-processing/pkg/walletsdk"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// AccountKeys keeps the public account keys of owners (owner_account_keys) and derives wallet
// addresses from them, without the seed: issuing addresses does not need the signer once
// the keys are stored.
//
// Keys come from dv-signer with its key id and identity signature; they are checked with
// the identity key from the config every time they are read, so a write to the database
// can not change the addresses. Unsigned keys (stored by the removed local signer) are
// refused until the owner is linked (signer link-owners signs them).
type AccountKeys struct {
	store      store.IStore
	sdk        *walletsdk.SDK
	signer     signer.Signer
	signerKeys *SignerKeys
	// identity is the dv-signer identity key.
	identity ed25519.PublicKey
}

func newAccountKeys(st store.IStore, sdk *walletsdk.SDK, sgn signer.Signer, signerKeys *SignerKeys, identity ed25519.PublicKey) *AccountKeys {
	return &AccountKeys{store: st, sdk: sdk, signer: sgn, signerKeys: signerKeys, identity: identity}
}

// Key returns the account key of (owner, blockchain, address type). A key that is not stored
// yet (an owner created before account keys) is fetched from the signer and stored in tx.
func (s *AccountKeys) Key(
	ctx context.Context,
	tx pgx.Tx,
	ownerID uuid.UUID,
	blockchain wconstants.BlockchainType,
	addressType string,
) (walletsdk.AccountKey, error) {
	chain, err := walletsdk.AccountChainOf(blockchain)
	if err != nil {
		return walletsdk.AccountKey{}, err
	}

	addressType, err = walletsdk.AccountAddressType(chain, addressType)
	if err != nil {
		return walletsdk.AccountKey{}, fmt.Errorf("address type of %s: %w", blockchain, err)
	}

	params := repo_wallets.GetAccountKeyParams{OwnerID: ownerID, Chain: string(chain), AddressType: addressType}
	row, err := s.store.Wallets().Common(repos.WithTx(tx)).GetAccountKey(ctx, params)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if row, err = s.fetch(ctx, tx, ownerID, params); err != nil {
			return walletsdk.AccountKey{}, err
		}
	case err != nil:
		return walletsdk.AccountKey{}, fmt.Errorf("read account key: %w", err)
	}

	key := walletsdk.AccountKey{
		Chain:       walletsdk.AccountChain(row.Chain),
		AddressType: row.AddressType,
		Path:        row.Path,
		PublicKey:   row.PublicKey,
		ChainCode:   row.ChainCode,
	}

	// only keys signed by dv-signer: a key stored without a signature (the removed local
	// signer) is not trusted, the owner must be linked first (dv-processing signer link-owners)
	if !row.KeyID.Valid {
		return walletsdk.AccountKey{}, fmt.Errorf("owner %s: account key %s %s is not signed by dv-signer: link the owner (signer link-owners)",
			ownerID, row.Chain, row.AddressType)
	}
	if s.identity == nil {
		return walletsdk.AccountKey{}, errors.New("signer.identity_public_key is not configured")
	}
	signed := signer.AccountKey{AccountKey: key, KeyID: row.KeyID.String, Signature: row.Signature}
	if err := signerpb.VerifyAccountKey(s.identity, signed); err != nil {
		return walletsdk.AccountKey{}, fmt.Errorf("owner %s: %w", ownerID, err)
	}

	return key, nil
}

// fetch gets the owner's account keys from the signer, stores them in tx and reads the key back.
func (s *AccountKeys) fetch(
	ctx context.Context,
	tx pgx.Tx,
	ownerID uuid.UUID,
	params repo_wallets.GetAccountKeyParams,
) (*models.OwnerAccountKey, error) {
	keys, err := s.signer.AccountKeys(ctx, ownerID)
	if err != nil {
		return nil, fmt.Errorf("get account keys from the signer: %w", err)
	}

	if err := s.save(ctx, tx, ownerID, keys); err != nil {
		return nil, err
	}

	row, err := s.store.Wallets().Common(repos.WithTx(tx)).GetAccountKey(ctx, params)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("the signer has no account key %s %s", params.Chain, params.AddressType)
	}

	return row, err
}

// addressDeriver derives the address of a sequence.
type addressDeriver func(ctx context.Context, sequence int32) (string, error)

// deriver returns the address derivation of (owner, blockchain, address type). The account
// key is fetched here, before the caller locks a sequence: it may ask the signer. For a
// blockchain without account keys (TON) every address is asked from the signer.
func (s *AccountKeys) deriver(
	ctx context.Context,
	tx pgx.Tx,
	ownerID uuid.UUID,
	blockchain wconstants.BlockchainType,
	addressType string,
) (addressDeriver, error) {
	if !walletsdk.HasAccountKey(blockchain) {
		// read in tx: the link of an owner being created is not committed yet
		keyID, err := s.store.Wallets().Common(repos.WithTx(tx)).GetSignerKeyID(ctx, ownerID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("signer key of owner %s: %w", ownerID, signer.ErrNoKey)
		}
		if err != nil {
			return nil, fmt.Errorf("get signer key of owner %s: %w", ownerID, err)
		}
		return func(ctx context.Context, sequence int32) (string, error) {
			addresses, err := s.signerAddresses(ctx, ownerID, keyID, blockchain, []int32{sequence})
			if err != nil {
				return "", err
			}
			return addresses[0], nil
		}, nil
	}

	key, err := s.Key(ctx, tx, ownerID, blockchain, addressType)
	if err != nil {
		return nil, fmt.Errorf("get account key: %w", err)
	}
	return func(_ context.Context, sequence int32) (string, error) {
		if sequence < 0 {
			return "", fmt.Errorf("negative sequence %d", sequence)
		}
		return s.sdk.AddressFromAccount(blockchain, key, uint32(sequence))
	}, nil
}

// signerAddresses asks the signer for the addresses of the sequences and checks each against
// its public key: a signer of another TON network returns other addresses.
func (s *AccountKeys) signerAddresses(
	ctx context.Context,
	ownerID uuid.UUID,
	keyID string,
	blockchain wconstants.BlockchainType,
	sequences []int32,
) ([]string, error) {
	if blockchain != wconstants.BlockchainTypeTON {
		return nil, fmt.Errorf("addresses of %s are not derived by the signer", blockchain)
	}
	req := signer.DeriveRequest{OwnerID: ownerID, KeyID: keyID, Blockchain: blockchain, Sequences: make([]uint32, len(sequences))}
	for i, sequence := range sequences {
		if sequence < 0 {
			return nil, fmt.Errorf("negative sequence %d", sequence)
		}
		req.Sequences[i] = uint32(sequence)
	}

	derived, err := s.signer.DeriveAddresses(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("derive %s addresses in the signer: %w", blockchain, err)
	}
	if len(derived) != len(sequences) {
		return nil, fmt.Errorf("the signer returned %d %s addresses for %d", len(derived), blockchain, len(sequences))
	}

	res := make([]string, len(derived))
	for i, d := range derived {
		if len(d.PublicKey) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("the signer returned a malformed %s public key", blockchain)
		}
		if want := s.sdk.TON.WalletAddress(d.PublicKey).String(); d.Address != want {
			return nil, fmt.Errorf("the signer returned %s address %s, expected %s: networks.testnet of dv-signer must match blockchain.ton.network",
				blockchain, d.Address, want)
		}
		res[i] = d.Address
	}
	return res, nil
}

// Address derives the address of the sequence.
func (s *AccountKeys) Address(
	ctx context.Context,
	tx pgx.Tx,
	ownerID uuid.UUID,
	blockchain wconstants.BlockchainType,
	addressType string,
	sequence int32,
) (string, error) {
	derive, err := s.deriver(ctx, tx, ownerID, blockchain, addressType)
	if err != nil {
		return "", err
	}

	return derive(ctx, sequence)
}

// Create hands the mnemonic of a new owner (req.OwnerID) to the signer and stores the
// account keys in tx, the transaction that creates the owner. Returns the master
// fingerprint of the key.
func (s *AccountKeys) Create(ctx context.Context, tx pgx.Tx, req signer.CreateKeyRequest) (string, error) {
	created, err := s.signer.CreateKey(ctx, req)
	if err != nil {
		return "", fmt.Errorf("create signer key: %w", err)
	}

	return created.MasterFingerprint, s.save(ctx, tx, req.OwnerID, created.Keys)
}

func (s *AccountKeys) save(ctx context.Context, tx pgx.Tx, ownerID uuid.UUID, keys []signer.AccountKey) error {
	// keys from dv-signer link the owner to its key: from now on it is signed remotely
	var keyID string
	for _, key := range keys {
		if key.KeyID == "" && keyID == "" {
			continue
		}
		if keyID == "" {
			keyID = key.KeyID
		}
		if key.KeyID != keyID {
			return fmt.Errorf("account keys of several signer keys (%q, %q)", keyID, key.KeyID)
		}
	}
	if keyID != "" {
		if err := s.signerKeys.link(ctx, tx, ownerID, keyID); err != nil {
			return err
		}
	}

	return s.saveKeys(ctx, tx, ownerID, keys)
}

// saveKeys stores account keys in tx; a stored key is kept.
func (s *AccountKeys) saveKeys(ctx context.Context, tx pgx.Tx, ownerID uuid.UUID, keys []signer.AccountKey) error {
	for _, key := range keys {
		// the path is the one processing derives with: a key of another path is refused
		path, err := s.sdk.AccountPath(key.Chain, key.AddressType)
		if err != nil {
			return fmt.Errorf("account key %s %s: %w", key.Chain, key.AddressType, err)
		}
		if key.Path != path {
			return fmt.Errorf("account key %s %s: path %q, expected %q", key.Chain, key.AddressType, key.Path, path)
		}

		if err := s.store.Wallets().Common(repos.WithTx(tx)).CreateAccountKey(ctx, repo_wallets.CreateAccountKeyParams{
			OwnerID:     ownerID,
			Chain:       string(key.Chain),
			AddressType: key.AddressType,
			Path:        key.Path,
			PublicKey:   key.PublicKey,
			ChainCode:   key.ChainCode,
			KeyID:       pgtype.Text{String: key.KeyID, Valid: key.KeyID != ""},
			Signature:   key.Signature,
		}); err != nil {
			return fmt.Errorf("store account key %s %s: %w", key.Chain, key.AddressType, err)
		}
	}

	return nil
}
