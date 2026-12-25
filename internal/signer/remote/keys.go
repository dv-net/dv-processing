package remote

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"
	signerv1 "github.com/dv-net/dv-signer/api/signer/v1"
	"github.com/dv-net/dv-signer/pkg/attest"
	"github.com/dv-net/dv-signer/pkg/importseal"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/signer/signerpb"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

// AccountKeys implements signer.Signer: the signed account keys of the owner's key,
// verified with the configured identity key.
func (s *Signer) AccountKeys(ctx context.Context, ownerID uuid.UUID) ([]signer.AccountKey, error) {
	keyID, err := s.keyID(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	return s.AccountKeysOf(ctx, keyID)
}

// AccountKeysOf returns the signed account keys of a dv-signer key, verified with the
// identity key, whether or not an owner is linked to it (migration).
func (s *Signer) AccountKeysOf(ctx context.Context, keyID string) ([]signer.AccountKey, error) {
	ctx, cancel := s.call(ctx)
	defer cancel()

	resp, err := s.client.GetAccountPublicKeys(ctx, connect.NewRequest(&signerv1.GetAccountPublicKeysRequest{KeyId: keyID}))
	if err != nil {
		return nil, wrapError("get account public keys", err)
	}

	return s.accountKeys(keyID, resp.Msg.GetAccountPublicKeys())
}

func (s *Signer) accountKeys(keyID string, pks []*signerv1.AccountPublicKey) ([]signer.AccountKey, error) {
	keys := make([]signer.AccountKey, 0, len(pks))
	for _, pk := range pks {
		key, ok, err := signerpb.AccountKey(s.identity, keyID, pk)
		if err != nil {
			return nil, fmt.Errorf("account key %s %s: %w", pk.GetChain(), pk.GetAddressType(), err)
		}
		if ok {
			keys = append(keys, key)
		}
	}
	return keys, nil
}

// maxDerivations is the limit of dv-signer per DeriveAddresses request.
const maxDerivations = 1000

// DeriveAddresses implements signer.Signer. The response is not signed by the identity key,
// unlike account keys: it is trusted as far as the pinned connection is.
func (s *Signer) DeriveAddresses(ctx context.Context, req signer.DeriveRequest) ([]signer.DerivedAddress, error) {
	if req.KeyID == "" {
		return nil, errors.New("derive addresses: no signer key id")
	}
	res := make([]signer.DerivedAddress, 0, len(req.Sequences))
	for sequences := range slices.Chunk(req.Sequences, maxDerivations) {
		addresses, err := s.deriveAddresses(ctx, req.KeyID, req.Blockchain, sequences)
		if err != nil {
			return nil, err
		}
		res = append(res, addresses...)
	}
	return res, nil
}

func (s *Signer) deriveAddresses(ctx context.Context, keyID string, blockchain wconstants.BlockchainType, sequences []uint32) ([]signer.DerivedAddress, error) {
	derivations := make([]*signerv1.Derivation, len(sequences))
	for i, sequence := range sequences {
		d, err := signerpb.Derivation(&signer.Derivation{Blockchain: blockchain, Sequence: sequence})
		if err != nil {
			return nil, fmt.Errorf("derive addresses: %w", err)
		}
		derivations[i] = d
	}

	ctx, cancel := s.call(ctx)
	defer cancel()

	resp, err := s.client.DeriveAddresses(ctx, connect.NewRequest(&signerv1.DeriveAddressesRequest{KeyId: keyID, Derivations: derivations}))
	if err != nil {
		return nil, wrapError("derive addresses", err)
	}

	got := resp.Msg.GetAddresses()
	if len(got) != len(derivations) {
		return nil, fmt.Errorf("derive addresses: dv-signer returned %d addresses for %d", len(got), len(derivations))
	}
	res := make([]signer.DerivedAddress, len(got))
	for i, a := range got {
		if !proto.Equal(a.GetDerivation(), derivations[i]) {
			return nil, fmt.Errorf("derive addresses: dv-signer returned another derivation for %s sequence %d", blockchain, sequences[i])
		}
		res[i] = signer.DerivedAddress{Address: a.GetAddress(), PublicKey: a.GetPublicKey()}
	}
	return res, nil
}

// CreateKey implements signer.Signer: the key is created with the processing wallets of
// the new owner (sequence 0 in every blockchain). A sealed mnemonic is passed as it is
// (the client sealed it for this owner); a plain one is sealed here to the import key
// (verified with the identity key). The owner id is the owner_ref and the idempotency
// key: a retry of the same owner gets the same key.
func (s *Signer) CreateKey(ctx context.Context, req signer.CreateKeyRequest) (signer.CreatedKey, error) {
	var created signer.CreatedKey
	ownerRef := req.OwnerID.String()

	source := req.Sealed
	if source == nil {
		var err error
		if source, err = s.seal(ctx, ownerRef, req.Mnemonic, req.Passphrase); err != nil {
			return created, err
		}
	}

	bindings, err := s.newOwnerBindings()
	if err != nil {
		return created, fmt.Errorf("create key: %w", err)
	}

	ctx, cancel := s.call(ctx)
	defer cancel()

	resp, err := s.client.CreateKey(ctx, connect.NewRequest(&signerv1.CreateKeyRequest{
		IdempotencyKey:    ownerRef,
		OwnerRef:          ownerRef,
		ProcessingWallets: bindings,
		Source: &signerv1.CreateKeyRequest_ImportKey{ImportKey: &signerv1.ImportKey{
			SealedBlob:      source.Blob,
			EncapsulatedKey: source.EncapsulatedKey,
			ImportKeyId:     source.ImportKeyID,
		}},
	}))
	if err != nil {
		return created, wrapError("create key", err)
	}

	if resp.Msg.GetKeyId() == "" {
		return created, errors.New("create key: no key id in the response")
	}
	created.MasterFingerprint = resp.Msg.GetMasterFingerprint()
	created.Keys, err = s.accountKeys(resp.Msg.GetKeyId(), resp.Msg.GetAccountPublicKeys())
	return created, err
}

// seal seals a plain mnemonic of the owner to the current import key.
func (s *Signer) seal(ctx context.Context, ownerRef, mnemonic, passphrase string) (*signer.SealedMnemonic, error) {
	importKey, err := s.importKey(ctx)
	if err != nil {
		return nil, err
	}
	// the signer expects lowercase words separated by single spaces
	payload, err := proto.Marshal(&signerv1.ImportPayload{
		Mnemonic:   []byte(strings.Join(strings.Fields(strings.ToLower(mnemonic)), " ")),
		Passphrase: []byte(passphrase),
	})
	if err != nil {
		return nil, fmt.Errorf("create key: encode payload: %w", err)
	}
	encapsulated, sealed, err := importseal.Seal(importKey.GetPublicKey(), importKey.GetImportKeyId(), ownerRef, payload)
	clear(payload)
	if err != nil {
		return nil, fmt.Errorf("create key: %w", err)
	}
	return &signer.SealedMnemonic{ImportKeyID: importKey.GetImportKeyId(), EncapsulatedKey: encapsulated, Blob: sealed}, nil
}

// ImportKey implements signer.Signer: the current import key, its identity signature and
// expiry checked. Clients check the signature again with the identity key they pinned.
func (s *Signer) ImportKey(ctx context.Context) (signer.ImportKey, error) {
	k, err := s.importKey(ctx)
	if err != nil {
		return signer.ImportKey{}, err
	}
	return signer.ImportKey{
		ID:        k.GetImportKeyId(),
		PublicKey: k.GetPublicKey(),
		ExpiresAt: k.GetExpiresAt().AsTime(),
		Signature: k.GetSignature(),
		Identity:  s.identity,
	}, nil
}

// importKey fetches the current import key and checks its identity signature and expiry.
func (s *Signer) importKey(ctx context.Context) (*signerv1.GetImportKeyResponse, error) {
	ctx, cancel := s.call(ctx)
	defer cancel()

	resp, err := s.client.GetImportKey(ctx, connect.NewRequest(&signerv1.GetImportKeyRequest{}))
	if err != nil {
		return nil, wrapError("get import key", err)
	}
	k := resp.Msg

	if len(k.GetPublicKey()) != 32 || k.GetExpiresAt() == nil {
		return nil, errors.New("get import key: malformed import key")
	}
	content := attest.ImportKey{ID: k.GetImportKeyId(), ExpiresAt: k.GetExpiresAt().AsTime().Unix()}
	copy(content.PublicKey[:], k.GetPublicKey())
	msg, err := content.Message()
	if err != nil {
		return nil, fmt.Errorf("get import key: %w", err)
	}
	if err := attest.Verify(s.identity, msg, k.GetSignature()); err != nil {
		return nil, errors.New("get import key: the import key is not signed by the configured dv-signer identity")
	}
	if !time.Now().Before(k.GetExpiresAt().AsTime()) {
		return nil, fmt.Errorf("get import key: %w: the import key has expired", signer.ErrUnavailable)
	}

	return k, nil
}

// newOwnerBindings are the processing wallets a new owner gets: sequence 0 in every
// blockchain (owners.Create creates them first). EVM blockchains and TON that are not
// enabled are left out: they are registered when enabled.
func (s *Signer) newOwnerBindings() ([]*signerv1.ProcessingWalletBinding, error) {
	var bindings []*signerv1.ProcessingWalletBinding
	for _, blockchain := range wconstants.AllBlockchains {
		if !s.bindable(blockchain) {
			continue
		}
		b, err := s.binding(blockchain, 0)
		if err != nil {
			return nil, err
		}
		bindings = append(bindings, b)
	}
	return bindings, nil
}

// RegisterProcessingWallet implements signer.Signer. A binding that already exists with
// the same sequence is fine; another sequence is an error. Blockchains that are not
// enabled (Networks) are skipped.
func (s *Signer) RegisterProcessingWallet(ctx context.Context, ownerID uuid.UUID, blockchain wconstants.BlockchainType, sequence uint32) error {
	if !s.bindable(blockchain) {
		// e.g. a disabled EVM blockchain has no chain id: the wallet stays unbound and
		// dv-signer refuses payouts from it until it is registered
		return nil
	}

	keyID, err := s.keyID(ctx, ownerID)
	if err != nil {
		return err
	}

	b, err := s.binding(blockchain, sequence)
	if err != nil {
		return fmt.Errorf("register processing wallet: %w", err)
	}

	ctx, cancel := s.call(ctx)
	defer cancel()

	_, err = s.client.RegisterProcessingWallet(ctx, connect.NewRequest(&signerv1.RegisterProcessingWalletRequest{KeyId: keyID, Binding: b}))
	if connect.CodeOf(err) != connect.CodeAlreadyExists {
		if err != nil {
			return wrapError("register processing wallet", err)
		}
		return nil
	}

	list, err := s.client.ListProcessingWallets(ctx, connect.NewRequest(&signerv1.ListProcessingWalletsRequest{KeyId: keyID}))
	if err != nil {
		return wrapError("list processing wallets", err)
	}
	for _, have := range list.Msg.GetBindings() {
		if have.GetChain() == b.GetChain() && have.GetEvmChainId() == b.GetEvmChainId() {
			if have.GetSequence() != sequence {
				return fmt.Errorf("register processing wallet: dv-signer has sequence %d of %s, processing has %d", have.GetSequence(), blockchain, sequence)
			}
			return nil
		}
	}
	return fmt.Errorf("register processing wallet: dv-signer refused the binding of %s", blockchain)
}

// SyncProcessingWallets implements signer.Signer: one ListProcessingWallets, then
// RegisterProcessingWallet for each missing binding. Blockchains that are not enabled
// (Networks) are skipped.
func (s *Signer) SyncProcessingWallets(ctx context.Context, ownerID uuid.UUID, sequences map[wconstants.BlockchainType]uint32) (int, error) {
	keyID, err := s.keyID(ctx, ownerID)
	if err != nil {
		return 0, err
	}

	listCtx, cancel := s.call(ctx)
	list, err := s.client.ListProcessingWallets(listCtx, connect.NewRequest(&signerv1.ListProcessingWalletsRequest{KeyId: keyID}))
	cancel()
	if err != nil {
		return 0, wrapError("list processing wallets", err)
	}
	type bindingKey struct {
		chain   signerv1.Chain
		chainID uint64
	}
	have := make(map[bindingKey]uint32, len(list.Msg.GetBindings()))
	for _, b := range list.Msg.GetBindings() {
		have[bindingKey{b.GetChain(), b.GetEvmChainId()}] = b.GetSequence()
	}

	registered := 0
	for _, blockchain := range wconstants.AllBlockchains {
		sequence, ok := sequences[blockchain]
		if !ok || !s.bindable(blockchain) {
			continue
		}
		b, err := s.binding(blockchain, sequence)
		if err != nil {
			return registered, fmt.Errorf("sync processing wallets: %w", err)
		}
		if seq, ok := have[bindingKey{b.GetChain(), b.GetEvmChainId()}]; ok {
			if seq != sequence {
				return registered, fmt.Errorf("sync processing wallets: dv-signer has sequence %d of %s, processing has %d", seq, blockchain, sequence)
			}
			continue
		}
		if err := s.RegisterProcessingWallet(ctx, ownerID, blockchain, sequence); err != nil {
			return registered, err
		}
		have[bindingKey{b.GetChain(), b.GetEvmChainId()}] = sequence
		registered++
	}
	return registered, nil
}
