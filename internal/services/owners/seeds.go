package owners

import (
	"context"

	"github.com/dv-net/dv-processing/internal/store/repos"
	"github.com/dv-net/dv-processing/pkg/encryption"
	"github.com/jackc/pgx/v5"
)

// The mnemonics stored in owners are not used by processing any more: dv-signer keeps
// the keys. Until they are wiped (dv-processing signer wipe-secrets) they stay encrypted
// at rest.

func (s *Service) EncryptSeedsForAllOwners(ctx context.Context) error {
	owners, err := s.store.Owners().GetAll(ctx)
	if err != nil {
		return err
	}

	err = pgx.BeginTxFunc(ctx, s.store.PSQLConn(), pgx.TxOptions{}, func(tx pgx.Tx) error {
		for _, owner := range owners {
			// '': wiped (dv-processing signer wipe-secrets)
			if owner.Mnemonic == "" || encryption.IsEncrypted(owner.Mnemonic) {
				continue
			}

			mnemonic, err := encryption.Encrypt(owner.Mnemonic, owner.ID.String())
			if err != nil {
				return err
			}

			if err := s.store.Owners(repos.WithTx(tx)).UpdateMnemonic(ctx, owner.ID, mnemonic); err != nil {
				return err
			}
		}
		return nil
	})

	return err
}

func (s *Service) DecryptSeedsForAllOwners(ctx context.Context) error {
	owners, err := s.store.Owners().GetAll(ctx)
	if err != nil {
		return err
	}

	err = pgx.BeginTxFunc(ctx, s.store.PSQLConn(), pgx.TxOptions{}, func(tx pgx.Tx) error {
		for _, owner := range owners {
			if !encryption.IsEncrypted(owner.Mnemonic) {
				continue
			}

			mnemonic, err := encryption.Decrypt(owner.Mnemonic, owner.ID.String())
			if err != nil {
				return err
			}

			if err := s.store.Owners(repos.WithTx(tx)).UpdateMnemonic(ctx, owner.ID, mnemonic); err != nil {
				return err
			}
		}
		return nil
	})

	return err
}
