package remote

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"connectrpc.com/connect"
	signerv1 "github.com/dv-net/dv-signer/api/signer/v1"
	"github.com/dv-net/dv-signer/pkg/importseal"
	"google.golang.org/protobuf/proto"

	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/signer/signerpb"
)

// maxMigratedWallets is the limit of dv-signer per MigrateOwner request.
const maxMigratedWallets = 1000

var _ signer.Migrator = (*Signer)(nil)

// MigrateOwner implements signer.Migrator: the secrets are sealed to the import key
// (verified with the identity key), the wallets go in the clear. dv-signer re-derives the
// processing wallets and the first hot wallets (at most 1000 in all); the caller checks
// every wallet against the returned account keys. Wallets of blockchains dv-signer has no
// chain for (TON) and of EVM blockchains that are not enabled are left out, as their cold
// wallets: a disabled EVM blockchain is bound when enabled.
func (s *Signer) MigrateOwner(ctx context.Context, m signer.Migration) (signer.MigrationResult, error) {
	var res signer.MigrationResult
	ownerRef := m.OwnerID.String()

	wallets := make([]*signerv1.MigratedWallet, 0, len(m.Wallets))
	for _, w := range m.Wallets {
		b, err := s.binding(w.Blockchain, w.Sequence)
		if err != nil {
			continue
		}
		wallets = append(wallets, &signerv1.MigratedWallet{
			Chain: b.GetChain(), EvmChainId: b.GetEvmChainId(), Sequence: w.Sequence, Address: w.Address, Processing: w.Processing,
		})
	}
	// processing wallets first: they must be in the request, hot wallets may be cut
	slices.SortStableFunc(wallets, func(a, b *signerv1.MigratedWallet) int {
		return cmp.Compare(boolInt(b.GetProcessing()), boolInt(a.GetProcessing()))
	})
	wallets = wallets[:min(len(wallets), maxMigratedWallets)]

	var cold []*signerv1.MigratedColdWallets
	for blockchain, addresses := range m.Cold {
		if _, err := s.binding(blockchain, 0); err != nil {
			continue
		}
		chain, err := signerpb.BlockchainChain(blockchain)
		if err != nil {
			continue
		}
		// dv-signer keeps one list per chain: the EVM blockchains are merged
		i := slices.IndexFunc(cold, func(c *signerv1.MigratedColdWallets) bool { return c.GetChain() == chain })
		if i < 0 {
			i = len(cold)
			cold = append(cold, &signerv1.MigratedColdWallets{Chain: chain})
		}
		for _, a := range addresses {
			if !slices.Contains(cold[i].Addresses, a) {
				cold[i].Addresses = append(cold[i].Addresses, a)
			}
		}
	}
	slices.SortFunc(cold, func(a, b *signerv1.MigratedColdWallets) int { return cmp.Compare(a.GetChain(), b.GetChain()) })

	importKey, err := s.importKey(ctx)
	if err != nil {
		return res, err
	}
	payload, err := proto.Marshal(&signerv1.MigrationPayload{Mnemonic: m.Mnemonic, Passphrase: m.Passphrase, TotpSecret: m.TOTPSecret})
	if err != nil {
		return res, fmt.Errorf("migrate owner: encode payload: %w", err)
	}
	encapsulated, sealed, err := importseal.SealMigration(importKey.GetPublicKey(), importKey.GetImportKeyId(), ownerRef, payload)
	clear(payload)
	if err != nil {
		return res, fmt.Errorf("migrate owner: %w", err)
	}

	callCtx, cancel := s.call(ctx)
	resp, err := s.client.MigrateOwner(callCtx, connect.NewRequest(&signerv1.MigrateOwnerRequest{
		OwnerRef:        ownerRef,
		ImportKeyId:     importKey.GetImportKeyId(),
		EncapsulatedKey: encapsulated,
		SealedBlob:      sealed,
		Wallets:         wallets,
		ColdWallets:     cold,
	}))
	cancel()
	if err != nil {
		return res, wrapError("migrate owner", err)
	}

	res.KeyID = resp.Msg.GetKeyId()
	res.AlreadyImported = resp.Msg.GetAlreadyImported()
	if res.KeyID == "" {
		return res, errors.New("migrate owner: no key id in the response")
	}
	for _, cl := range resp.Msg.GetColdLists() {
		if cl.GetKeyId() != res.KeyID {
			return res, fmt.Errorf("migrate owner: cold list of another key %s", cl.GetKeyId())
		}
		chain, err := signerpb.ColdListChain(cl.GetChain())
		if err != nil {
			return res, fmt.Errorf("migrate owner: %w", err)
		}
		list, err := signerpb.ColdList(s.identity, chain, cl)
		if err != nil {
			return res, fmt.Errorf("migrate owner: %w", err)
		}
		res.ColdLists = append(res.ColdLists, list)
	}
	if res.Keys, err = s.AccountKeysOf(ctx, res.KeyID); err != nil {
		return res, err
	}
	return res, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
