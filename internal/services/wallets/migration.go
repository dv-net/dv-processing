package wallets

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/store/repos"
	"github.com/dv-net/dv-processing/internal/store/repos/repo_wallets"
	"github.com/dv-net/dv-processing/pkg/walletsdk"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

// MigratedOwner is an owner imported into dv-signer (dv-signer admin import-owners) with
// what dv-signer returned for it.
type MigratedOwner struct {
	OwnerID uuid.UUID
	KeyID   string
	// Keys are the signed account keys of KeyID, verified with the identity key.
	Keys []signer.AccountKey
	// ColdLists are the attested cold lists of the import, verified with the identity key.
	ColdLists []*signer.ColdList
}

// LinkReport tells what LinkMigrated did.
type LinkReport struct {
	// AlreadyLinked: the owner was linked to this key before; nothing was changed.
	AlreadyLinked bool
	// Wallets is the number of hot and processing wallets whose addresses were checked.
	Wallets int
	// KeysSigned and KeysCreated count account keys that got the signature of dv-signer
	// and that were not stored yet.
	KeysSigned, KeysCreated int
	ColdLists               int
}

// LinkMigrated links a migrated owner to its dv-signer key in tx: from the commit on the
// owner is signed by dv-signer (signer.mode = remote). Before, every hot and processing
// wallet of the owner must derive from the signed account keys to its stored address,
// and stored account keys must be the same keys: any difference is an error and nothing
// is linked. The stored keys get the signature, the import's cold lists are stored.
func (s *Service) LinkMigrated(ctx context.Context, tx pgx.Tx, m MigratedOwner) (LinkReport, error) {
	var rep LinkReport
	common := s.store.Wallets().Common(repos.WithTx(tx))

	have, err := common.GetSignerKeyID(ctx, m.OwnerID)
	switch {
	case err == nil && have == m.KeyID:
		rep.AlreadyLinked = true
		return rep, nil
	case err == nil:
		return rep, fmt.Errorf("owner is linked to dv-signer key %s, the import made %s", have, m.KeyID)
	case !errors.Is(err, pgx.ErrNoRows):
		return rep, fmt.Errorf("read the link of the owner: %w", err)
	}

	if len(m.Keys) == 0 {
		return rep, errors.New("dv-signer returned no account keys")
	}
	for _, k := range m.Keys {
		if k.KeyID != m.KeyID {
			return rep, fmt.Errorf("account key %s %s belongs to dv-signer key %q, not %q", k.Chain, k.AddressType, k.KeyID, m.KeyID)
		}
	}

	if rep.Wallets, err = s.checkMigratedAddresses(ctx, tx, m); err != nil {
		return rep, err
	}
	if rep.KeysSigned, rep.KeysCreated, err = s.signStoredKeys(ctx, tx, m); err != nil {
		return rep, err
	}
	if err := s.accountKeys.signerKeys.link(ctx, tx, m.OwnerID, m.KeyID); err != nil {
		return rep, err
	}

	for _, l := range m.ColdLists {
		if l.Version == 0 || l.Version > math.MaxInt64 {
			return rep, fmt.Errorf("cold list %s: version %d", l.Chain, l.Version)
		}
		if err := common.SaveColdList(ctx, repo_wallets.SaveColdListParams{
			OwnerID:    m.OwnerID,
			Chain:      l.Chain,
			Version:    int64(l.Version),
			ActiveFrom: pgtype.Timestamptz{Time: l.ActiveFrom, Valid: true},
			Addresses:  l.Addresses,
			List:       l.Raw,
		}); err != nil {
			return rep, fmt.Errorf("save cold list %s: %w", l.Chain, err)
		}
		rep.ColdLists++
	}

	return rep, nil
}

// checkMigratedAddresses derives every hot and processing wallet of the owner from the
// signed keys. BTC and LTC hot wallets do not keep their address type: any key of the
// chain that derives the address matches.
func (s *Service) checkMigratedAddresses(ctx context.Context, tx pgx.Tx, m MigratedOwner) (int, error) {
	type wallet struct {
		kind       string
		blockchain wconstants.BlockchainType
		address    string
		sequence   int32
	}
	var wallets []wallet

	hot, err := s.store.Wallets().Hot(repos.WithTx(tx)).GetAllByOwnerID(ctx, m.OwnerID)
	if err != nil {
		return 0, fmt.Errorf("get hot wallets: %w", err)
	}
	for _, w := range hot {
		wallets = append(wallets, wallet{"hot", w.Blockchain, w.Address, w.Sequence})
	}
	processing, err := s.store.Wallets().Processing(repos.WithTx(tx)).GetAllByOwnerID(ctx, m.OwnerID)
	if err != nil {
		return 0, fmt.Errorf("get processing wallets: %w", err)
	}
	for _, w := range processing {
		wallets = append(wallets, wallet{"processing", w.Blockchain, w.Address, w.Sequence})
	}

	// wallets without an account key (TON): their addresses are asked from dv-signer at once
	var (
		tonWallets   []wallet
		tonSequences []int32
	)
	for _, w := range wallets {
		if w.sequence < 0 {
			return 0, fmt.Errorf("%s wallet %s %s: negative sequence", w.kind, w.blockchain, w.address)
		}
		if w.blockchain == wconstants.BlockchainTypeTON {
			tonWallets = append(tonWallets, w)
			tonSequences = append(tonSequences, w.sequence)
			continue
		}
		chain, err := walletsdk.AccountChainOf(w.blockchain)
		if err != nil {
			return 0, fmt.Errorf("%s wallet %s %s: %w", w.kind, w.blockchain, w.address, err)
		}
		matched := false
		for _, k := range m.Keys {
			if k.Chain != chain {
				continue
			}
			addr, err := s.sdk.AddressFromAccount(w.blockchain, k.AccountKey, uint32(w.sequence))
			if err == nil && addr == w.address {
				matched = true
				break
			}
		}
		if !matched {
			return 0, fmt.Errorf("%s wallet %s %s (sequence %d) does not derive from the dv-signer key: addresses would change",
				w.kind, w.blockchain, w.address, w.sequence)
		}
	}

	if len(tonWallets) > 0 {
		addresses, err := s.accountKeys.signerAddresses(ctx, m.OwnerID, m.KeyID, wconstants.BlockchainTypeTON, tonSequences)
		if err != nil {
			return 0, err
		}
		for i, w := range tonWallets {
			if addresses[i] != w.address {
				return 0, fmt.Errorf("%s wallet %s %s (sequence %d) does not derive from the dv-signer key: addresses would change",
					w.kind, w.blockchain, w.address, w.sequence)
			}
		}
	}
	return len(wallets), nil
}

// signStoredKeys attaches the signature to account keys stored by the former local signer and
// stores the missing ones. A stored key that differs is an error.
func (s *Service) signStoredKeys(ctx context.Context, tx pgx.Tx, m MigratedOwner) (int, int, error) {
	common := s.store.Wallets().Common(repos.WithTx(tx))
	signed, created := 0, 0
	var missing []signer.AccountKey

	for _, k := range m.Keys {
		row, err := common.GetAccountKey(ctx, repo_wallets.GetAccountKeyParams{OwnerID: m.OwnerID, Chain: string(k.Chain), AddressType: k.AddressType})
		if errors.Is(err, pgx.ErrNoRows) {
			missing = append(missing, k)
			continue
		}
		if err != nil {
			return 0, 0, fmt.Errorf("read account key %s %s: %w", k.Chain, k.AddressType, err)
		}
		if !bytes.Equal(row.PublicKey, k.PublicKey) || !bytes.Equal(row.ChainCode, k.ChainCode) || row.Path != k.Path {
			return 0, 0, fmt.Errorf("stored account key %s %s differs from the dv-signer key: addresses would change", k.Chain, k.AddressType)
		}
		if row.KeyID.Valid {
			if row.KeyID.String != m.KeyID {
				return 0, 0, fmt.Errorf("stored account key %s %s belongs to dv-signer key %s", k.Chain, k.AddressType, row.KeyID.String)
			}
			continue
		}
		n, err := common.SignAccountKey(ctx, repo_wallets.SignAccountKeyParams{
			OwnerID: m.OwnerID, Chain: string(k.Chain), AddressType: k.AddressType,
			PublicKey: k.PublicKey, ChainCode: k.ChainCode,
			KeyID: pgtype.Text{String: m.KeyID, Valid: true}, Signature: k.Signature,
		})
		if err != nil {
			return 0, 0, fmt.Errorf("sign account key %s %s: %w", k.Chain, k.AddressType, err)
		}
		if n != 1 {
			return 0, 0, fmt.Errorf("sign account key %s %s: %d rows", k.Chain, k.AddressType, n)
		}
		signed++
	}

	if len(missing) > 0 {
		// save links nothing here: the keys carry the key id, the link is made by the caller
		if err := s.accountKeys.saveKeys(ctx, tx, m.OwnerID, missing); err != nil {
			return 0, 0, err
		}
		created = len(missing)
	}
	return signed, created, nil
}
