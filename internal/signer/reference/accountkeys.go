package reference

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"

	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	"github.com/google/uuid"
)

// AccountKeys implements signer.Signer: it derives the account keys from the owner's mnemonic.
func (s *Signer) AccountKeys(ctx context.Context, ownerID uuid.UUID) ([]signer.AccountKey, error) {
	mnemonic, passphrase, err := s.ownerSeed(ctx, ownerID)
	if err != nil {
		return nil, err
	}

	return s.accountKeys(mnemonic, passphrase)
}

// DeriveAddresses implements signer.Signer.
func (s *Signer) DeriveAddresses(ctx context.Context, req signer.DeriveRequest) ([]signer.DerivedAddress, error) {
	if s.sdk == nil {
		return nil, errors.New("derive addresses: wallet sdk is not set")
	}
	if req.Blockchain != wconstants.BlockchainTypeTON {
		return nil, fmt.Errorf("derive addresses: %s has account keys", req.Blockchain)
	}
	mnemonic, passphrase, err := s.ownerSeed(ctx, req.OwnerID)
	if err != nil {
		return nil, err
	}

	res := make([]signer.DerivedAddress, len(req.Sequences))
	for i, sequence := range req.Sequences {
		priv, address, err := s.sdk.TON.GenerateKey(mnemonic, passphrase, sequence)
		if err != nil {
			return nil, fmt.Errorf("derive addresses: %w", err)
		}
		pub, _ := priv.Public().(ed25519.PublicKey)
		res[i] = signer.DerivedAddress{Address: address.String(), PublicKey: pub}
	}
	return res, nil
}

// CreateKey implements signer.Signer. The local signer keeps nothing: the mnemonic stays
// in the owner row, where the other methods read it.
func (s *Signer) CreateKey(_ context.Context, req signer.CreateKeyRequest) (signer.CreatedKey, error) {
	if req.Sealed != nil {
		return signer.CreatedKey{}, errors.New("create key: the reference signer can not open a sealed mnemonic")
	}
	keys, err := s.accountKeys(req.Mnemonic, req.Passphrase)
	return signer.CreatedKey{Keys: keys}, err
}

// ImportKey implements signer.Signer: the reference signer has no import key.
func (s *Signer) ImportKey(context.Context) (signer.ImportKey, error) {
	return signer.ImportKey{}, errors.New("import key: not supported by the reference signer")
}

func (s *Signer) accountKeys(mnemonic, passphrase string) ([]signer.AccountKey, error) {
	if s.sdk == nil {
		return nil, errors.New("account keys: wallet sdk is not set")
	}

	keys, err := s.sdk.AccountKeys(mnemonic, passphrase)
	if err != nil {
		return nil, fmt.Errorf("account keys: %w", err)
	}

	res := make([]signer.AccountKey, len(keys))
	for i, key := range keys {
		res[i] = signer.AccountKey{AccountKey: key}
	}

	return res, nil
}

// RegisterProcessingWallet implements signer.Signer: the local signer has no policy to tell.
func (s *Signer) RegisterProcessingWallet(context.Context, uuid.UUID, wconstants.BlockchainType, uint32) error {
	return nil
}

// Ready implements signer.Signer: the local signer is always ready.
func (s *Signer) Ready(context.Context, uuid.UUID) error { return nil }

// SyncProcessingWallets implements signer.Signer: the local signer has no bindings.
func (s *Signer) SyncProcessingWallets(context.Context, uuid.UUID, map[wconstants.BlockchainType]uint32) (int, error) {
	return 0, nil
}

// SecondFactor implements signer.Signer: processing keeps the TOTP of local owners.
func (s *Signer) SecondFactor(context.Context, uuid.UUID) (signer.SecondFactor, error) {
	return nil, nil //nolint:nilnil // nil means "not in dv-signer"
}
