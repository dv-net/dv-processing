package wallets

import (
	"bytes"
	"context"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dv-net/dv-processing/internal/models"
	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/store/repos"
	"github.com/dv-net/dv-processing/pkg/encryption"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

const ownerMigrationRetry = time.Minute

// errMigrationSkipped: the owner is linked meanwhile or another instance migrates it.
var errMigrationSkipped = errors.New("owner migration skipped")

// MigrationReport tells what a pass of the automatic migration did.
type MigrationReport struct {
	// Migrated owners were linked to a dv-signer key by this pass.
	Migrated int
	// Failed owners stay without a key: the errors are logged per owner.
	Failed int
}

// migrateOwners moves the owners created before dv-signer into it: for every owner
// without a dv-signer key it sends the stored mnemonic, passphrase, confirmed TOTP secret,
// wallets and active cold wallets to dv-signer (MigrateOwner) and links the owner to the
// key (LinkMigrated, the checks of link-owners). While dv-signer is unavailable or locked
// the pass is retried; an owner that fails otherwise is logged and retried at the next
// start. Nothing is wiped in processing.
func (s *Service) migrateOwners(ctx context.Context) {
	m, ok := s.signer.(signer.Migrator)
	if !ok {
		return
	}
	for {
		rep, err := s.MigrateOwners(ctx, m)
		switch {
		case err == nil:
			if rep.Migrated > 0 || rep.Failed > 0 {
				s.logger.Infow("owners migrated to dv-signer", "migrated", rep.Migrated, "failed", rep.Failed)
			}
			if rep.Failed > 0 {
				s.logger.Errorw("owners are not migrated to dv-signer: their transfers wait; see the errors above, "+
					"they are retried at the next start", "owners", rep.Failed)
			}
			return
		case errors.Is(err, signer.ErrUnavailable):
			s.logger.Warnw("dv-signer is unavailable, owners will be migrated later",
				"migrated", rep.Migrated, "retry_in", ownerMigrationRetry, "error", err)
		default:
			s.logger.Errorw("migrate owners to dv-signer", "migrated", rep.Migrated, "error", err)
			return
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(ownerMigrationRetry):
		}
	}
}

// MigrateOwners runs one pass of the automatic migration. An unavailable or locked
// dv-signer stops the pass (returned as the error); other errors are logged per owner.
func (s *Service) MigrateOwners(ctx context.Context, m signer.Migrator) (MigrationReport, error) {
	var rep MigrationReport
	owners, err := s.store.Wallets().Common().ListOwnersWithoutSignerKey(ctx)
	if err != nil {
		return rep, fmt.Errorf("list owners without a dv-signer key: %w", err)
	}
	if len(owners) > 0 {
		s.logger.Infow("migrating owners to dv-signer", "owners", len(owners))
	}

	for _, ownerID := range owners {
		if ctx.Err() != nil {
			return rep, ctx.Err()
		}
		link, res, err := s.MigrateOwner(ctx, m, ownerID)
		switch {
		case err == nil:
			rep.Migrated++
			s.logger.Infow("owner migrated to dv-signer", "owner_id", ownerID, "key_id", res.KeyID,
				"migrated_before", res.AlreadyImported, "wallets_checked", link.Wallets,
				"keys_signed", link.KeysSigned, "keys_stored", link.KeysCreated, "cold_lists", link.ColdLists)
		case errors.Is(err, errMigrationSkipped):
		case errors.Is(err, signer.ErrUnavailable):
			return rep, err
		default:
			rep.Failed++
			s.logger.Errorw("owner is not migrated to dv-signer", "owner_id", ownerID, "error", err)
		}
	}
	return rep, nil
}

// MigrateOwner migrates one owner in a transaction that holds its migration lock: the key
// is created in dv-signer (or the one created before is returned), then the owner is linked
// to it. errMigrationSkipped when the owner is linked already or locked by another instance.
func (s *Service) MigrateOwner(ctx context.Context, m signer.Migrator, ownerID uuid.UUID) (LinkReport, signer.MigrationResult, error) {
	var (
		link LinkReport
		res  signer.MigrationResult
	)
	err := pgx.BeginTxFunc(ctx, s.store.PSQLConn(), pgx.TxOptions{}, func(tx pgx.Tx) error {
		common := s.store.Wallets().Common(repos.WithTx(tx))
		locked, err := common.TryLockOwnerMigration(ctx, ownerID)
		if err != nil {
			return fmt.Errorf("lock the migration of the owner: %w", err)
		}
		if !locked {
			return errMigrationSkipped
		}
		if _, err := common.GetSignerKeyID(ctx, ownerID); err == nil {
			return errMigrationSkipped
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read the link of the owner: %w", err)
		}

		mig, err := s.ownerMigration(ctx, tx, ownerID)
		if err != nil {
			return err
		}
		defer wipeMigration(&mig)

		if res, err = m.MigrateOwner(ctx, mig); err != nil {
			return err
		}
		link, err = s.LinkMigrated(ctx, tx, MigratedOwner{OwnerID: ownerID, KeyID: res.KeyID, Keys: res.Keys, ColdLists: res.ColdLists})
		return err
	})
	return link, res, err
}

// ownerMigration reads what dv-signer needs to migrate the owner. The caller wipes it.
func (s *Service) ownerMigration(ctx context.Context, tx pgx.Tx, ownerID uuid.UUID) (signer.Migration, error) {
	mig := signer.Migration{OwnerID: ownerID, Cold: map[wconstants.BlockchainType][]string{}}

	owner, err := s.store.Owners(repos.WithTx(tx)).GetByID(ctx, ownerID)
	if err != nil {
		return mig, fmt.Errorf("get owner: %w", err)
	}
	if owner.Mnemonic == "" {
		return mig, errors.New("the owner has no mnemonic")
	}
	if mig.Mnemonic, err = openSecret(owner.Mnemonic, ownerID); err != nil {
		return mig, fmt.Errorf("mnemonic: %w", err)
	}
	if owner.PassPhrase.Valid {
		mig.Passphrase = []byte(owner.PassPhrase.String)
	}
	if mig.TOTPSecret, err = confirmedTOTPSecret(owner); err != nil {
		wipeMigration(&mig)
		return mig, fmt.Errorf("TOTP: %w", err)
	}

	hot, err := s.store.Wallets().Hot(repos.WithTx(tx)).GetAllByOwnerID(ctx, ownerID)
	if err != nil {
		wipeMigration(&mig)
		return mig, fmt.Errorf("get hot wallets: %w", err)
	}
	processing, err := s.store.Wallets().Processing(repos.WithTx(tx)).GetAllByOwnerID(ctx, ownerID)
	if err != nil {
		wipeMigration(&mig)
		return mig, fmt.Errorf("get processing wallets: %w", err)
	}
	for _, w := range processing {
		if w.Sequence < 0 {
			wipeMigration(&mig)
			return mig, fmt.Errorf("processing wallet %s of %s has sequence %d", w.Address, w.Blockchain, w.Sequence)
		}
		mig.Wallets = append(mig.Wallets, signer.MigratedWallet{Blockchain: w.Blockchain, Address: w.Address, Sequence: uint32(w.Sequence), Processing: true})
	}
	for _, w := range hot {
		if w.Sequence < 0 {
			wipeMigration(&mig)
			return mig, fmt.Errorf("hot wallet %s of %s has sequence %d", w.Address, w.Blockchain, w.Sequence)
		}
		mig.Wallets = append(mig.Wallets, signer.MigratedWallet{Blockchain: w.Blockchain, Address: w.Address, Sequence: uint32(w.Sequence)})
	}

	cold, err := s.store.Wallets().Cold(repos.WithTx(tx)).GetAllByOwnerID(ctx, ownerID)
	if err != nil {
		wipeMigration(&mig)
		return mig, fmt.Errorf("get cold wallets: %w", err)
	}
	for _, w := range cold {
		if w.IsActive {
			mig.Cold[w.Blockchain] = append(mig.Cold[w.Blockchain], w.Address)
		}
	}
	return mig, nil
}

func wipeMigration(m *signer.Migration) {
	clear(m.Mnemonic)
	clear(m.Passphrase)
	clear(m.TOTPSecret)
}

// openSecret returns a stored owner secret, decrypted when it is encrypted (pkg/encryption,
// the password is the owner id).
func openSecret(v string, ownerID uuid.UUID) ([]byte, error) {
	if !encryption.IsEncrypted(v) {
		return []byte(v), nil
	}
	plain, err := encryption.Decrypt(v, ownerID.String())
	if err != nil {
		return nil, errors.New("cannot decrypt: wrong owner id or damaged value")
	}
	return []byte(plain), nil
}

// confirmedTOTPSecret returns the raw secret of a confirmed authenticator of the owner or
// nil: otp_data when set (JSON, encrypted or not), else the legacy columns otp_secret
// (encrypted) and otp_confirmed. An authenticator that is not confirmed is not moved: the
// owner enrolls again in dv-signer.
func confirmedTOTPSecret(o *models.Owner) ([]byte, error) {
	var secret []byte
	confirmed := o.OtpConfirmed
	if o.OtpSecret.Valid && o.OtpSecret.String != "" {
		v, err := openSecret(o.OtpSecret.String, o.ID)
		if err != nil {
			return nil, err
		}
		secret = v
	}
	defer func() { clear(secret) }()

	if o.OtpData.Valid && o.OtpData.String != "" {
		data, err := openSecret(o.OtpData.String, o.ID)
		if err != nil {
			return nil, err
		}
		defer clear(data)
		var d struct {
			Secret    string `json:"otp_secret"`    //nolint:tagliatelle // the stored format of otp_data
			Confirmed bool   `json:"otp_confirmed"` //nolint:tagliatelle // the stored format of otp_data
		}
		if json.Unmarshal(data, &d) != nil {
			return nil, errors.New("otp_data is not valid")
		}
		clear(secret)
		if secret, err = openSecret(d.Secret, o.ID); err != nil {
			return nil, err
		}
		confirmed = d.Confirmed
	}
	if !confirmed {
		return nil, nil
	}

	b32 := bytes.ToUpper(bytes.TrimRight(bytes.TrimSpace(secret), "="))
	defer clear(b32)
	enc := base32.StdEncoding.WithPadding(base32.NoPadding)
	out := make([]byte, enc.DecodedLen(len(b32)))
	n, err := enc.Decode(out, b32)
	if err != nil || n == 0 {
		clear(out)
		return nil, errors.New("confirmed, but the secret is not base32")
	}
	return out[:n], nil
}
