package wallets

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/store/repos"
	"github.com/dv-net/dv-processing/internal/store/repos/repo_wallets"
)

// WipeCheck tells what was checked before the secrets of an owner are wiped.
type WipeCheck struct {
	KeyID string
	// Wallets is the number of hot and processing wallets derived from the dv-signer keys.
	Wallets int
	// TOTP: a confirmed TOTP of processing was found confirmed in dv-signer.
	TOTP bool
}

// WipeCandidates returns the owners linked to a dv-signer key that still keep a mnemonic,
// passphrase or TOTP secret in processing.
func (s *Service) WipeCandidates(ctx context.Context) ([]uuid.UUID, error) {
	ids, err := s.store.Wallets().Common().ListLinkedOwnersWithSecrets(ctx)
	if err != nil {
		return nil, fmt.Errorf("list linked owners with secrets: %w", err)
	}
	return ids, nil
}

// WipeOwnerSecrets checks that dv-signer can stand for processing for the owner and, when
// wipe is set, wipes the owner's mnemonic, passphrase and TOTP secret in the same
// transaction (under the migration lock of the owner). Checked now, against dv-signer:
//   - the owner is linked to a key and dv-signer returns its signed account keys;
//   - every hot and processing wallet derives from them to its stored address;
//   - the stored account keys are these keys, signed for this key id;
//   - a TOTP confirmed in processing is confirmed in dv-signer.
//
// Any failure leaves the owner as is.
func (s *Service) WipeOwnerSecrets(ctx context.Context, kr signer.KeyReader, ownerID uuid.UUID, wipe bool) (WipeCheck, error) {
	var check WipeCheck
	err := pgx.BeginTxFunc(ctx, s.store.PSQLConn(), pgx.TxOptions{}, func(tx pgx.Tx) error {
		common := s.store.Wallets().Common(repos.WithTx(tx))
		locked, err := common.TryLockOwnerMigration(ctx, ownerID)
		if err != nil {
			return fmt.Errorf("lock the owner: %w", err)
		}
		if !locked {
			return errors.New("the owner is being migrated by another processing instance, retry")
		}
		keyID, err := common.GetSignerKeyID(ctx, ownerID)
		if errors.Is(err, pgx.ErrNoRows) {
			return errors.New("the owner is not linked to a dv-signer key")
		}
		if err != nil {
			return fmt.Errorf("read the link of the owner: %w", err)
		}
		check.KeyID = keyID

		keys, err := kr.AccountKeysOf(ctx, keyID)
		if err != nil {
			return fmt.Errorf("account keys of dv-signer key %s: %w", keyID, err)
		}
		if len(keys) == 0 {
			return fmt.Errorf("dv-signer returned no account keys for key %s", keyID)
		}
		for _, k := range keys {
			if k.KeyID != keyID {
				return fmt.Errorf("account key %s %s belongs to dv-signer key %q, not %q", k.Chain, k.AddressType, k.KeyID, keyID)
			}
		}
		m := MigratedOwner{OwnerID: ownerID, KeyID: keyID, Keys: keys}
		if check.Wallets, err = s.checkMigratedAddresses(ctx, tx, m); err != nil {
			return err
		}
		if err := s.checkStoredKeys(ctx, tx, m); err != nil {
			return err
		}
		if check.TOTP, err = s.checkMigratedTOTP(ctx, tx, ownerID); err != nil {
			return err
		}

		if !wipe {
			return nil
		}
		n, err := common.WipeOwnerSecrets(ctx, ownerID)
		if err != nil {
			return fmt.Errorf("wipe: %w", err)
		}
		if n != 1 {
			return fmt.Errorf("wipe: %d rows", n)
		}
		return nil
	})
	return check, err
}

// checkStoredKeys: every account key of dv-signer is stored, equal and signed for its key id.
func (s *Service) checkStoredKeys(ctx context.Context, tx pgx.Tx, m MigratedOwner) error {
	common := s.store.Wallets().Common(repos.WithTx(tx))
	for _, k := range m.Keys {
		row, err := common.GetAccountKey(ctx, repo_wallets.GetAccountKeyParams{OwnerID: m.OwnerID, Chain: string(k.Chain), AddressType: k.AddressType})
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("account key %s %s of dv-signer is not stored in processing", k.Chain, k.AddressType)
		}
		if err != nil {
			return fmt.Errorf("read account key %s %s: %w", k.Chain, k.AddressType, err)
		}
		if !bytes.Equal(row.PublicKey, k.PublicKey) || !bytes.Equal(row.ChainCode, k.ChainCode) || row.Path != k.Path {
			return fmt.Errorf("stored account key %s %s differs from the dv-signer key", k.Chain, k.AddressType)
		}
		if !row.KeyID.Valid || row.KeyID.String != m.KeyID || len(row.Signature) == 0 {
			return fmt.Errorf("stored account key %s %s is not signed for dv-signer key %s", k.Chain, k.AddressType, m.KeyID)
		}
	}
	return nil
}

// checkMigratedTOTP: a TOTP confirmed in processing must be confirmed in dv-signer, else
// wiping it would turn the owner's 2FA off. Reports whether there was one.
func (s *Service) checkMigratedTOTP(ctx context.Context, tx pgx.Tx, ownerID uuid.UUID) (bool, error) {
	owner, err := s.store.Owners(repos.WithTx(tx)).GetByID(ctx, ownerID)
	if err != nil {
		return false, fmt.Errorf("get owner: %w", err)
	}
	secret, err := confirmedTOTPSecret(owner)
	if err != nil {
		return false, fmt.Errorf("TOTP of processing: %w", err)
	}
	if secret == nil {
		return false, nil
	}
	clear(secret)

	sf, err := s.signer.SecondFactor(ctx, ownerID)
	if err != nil {
		return false, fmt.Errorf("TOTP of dv-signer: %w", err)
	}
	st, err := sf.Status(ctx)
	if err != nil {
		return false, fmt.Errorf("TOTP of dv-signer: %w", err)
	}
	if st.State != signer.TOTPConfirmed {
		return false, errors.New("TOTP is confirmed in processing but not in dv-signer: wiping it would turn the owner's 2FA off " +
			"(the owner enrolls again through dv-signer first)")
	}
	return true, nil
}
