package owners

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dv-net/dv-processing/internal/models"
	"github.com/dv-net/dv-processing/internal/services/wallets"
	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/store/repos"
	"github.com/dv-net/dv-processing/internal/store/repos/repo_owners"
	"github.com/dv-net/dv-processing/internal/store/storecmn"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	"github.com/dv-net/go-bip39"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// reservationTTL is how long an owner id handed out by PrepareCreate waits for Create.
const reservationTTL = 30 * time.Minute

// PrepareCreateParams asks for an owner id and the import key of dv-signer.
type PrepareCreateParams struct {
	ClientID   uuid.UUID `validate:"required"`
	ExternalID string    `validate:"required"`
}

// PreparedOwner is what the client needs to seal the mnemonic of a new owner: the
// reserved owner id (it goes into the AAD) and the import key, signed by the identity key
// of dv-signer (the client checks the signature with the identity key it pinned).
type PreparedOwner struct {
	OwnerID   uuid.UUID
	ExpiresAt time.Time
	ImportKey signer.ImportKey
}

// PrepareCreate reserves an owner id for the client and the external id and returns it
// with the current import key of dv-signer.
func (s *Service) PrepareCreate(ctx context.Context, params PrepareCreateParams) (PreparedOwner, error) {
	var res PreparedOwner
	if err := s.validator.Struct(params); err != nil {
		return res, fmt.Errorf("validation error: %w", err)
	}
	if err := s.checkNewOwner(ctx, params.ClientID, params.ExternalID); err != nil {
		return res, err
	}

	ik, err := s.signer.ImportKey(ctx)
	if err != nil {
		return res, fmt.Errorf("import key of dv-signer: %w", err)
	}

	res = PreparedOwner{OwnerID: uuid.New(), ExpiresAt: time.Now().Add(reservationTTL), ImportKey: ik}
	if ik.ExpiresAt.Before(res.ExpiresAt) {
		res.ExpiresAt = ik.ExpiresAt
	}
	repo := s.store.Owners()
	if err := repo.DeleteExpiredReservations(ctx); err != nil {
		return res, fmt.Errorf("delete expired reservations: %w", err)
	}
	if err := repo.CreateReservation(ctx, repo_owners.CreateReservationParams{
		ID:         res.OwnerID,
		ClientID:   params.ClientID,
		ExternalID: params.ExternalID,
		ExpiresAt:  pgtype.Timestamptz{Time: res.ExpiresAt, Valid: true},
	}); err != nil {
		return res, fmt.Errorf("reserve owner id: %w", err)
	}
	return res, nil
}

// CreateParams creates an owner. Sealed is the mnemonic sealed by the client for dv-signer
// with OwnerID reserved by PrepareCreate: processing never sees the mnemonic. Mnemonic
// (deprecated) is the old way: processing seals it itself; it is not stored either.
type CreateParams struct {
	ClientID   uuid.UUID `json:"client_id" validate:"required"`
	ExternalID string    `json:"external_id" validate:"required"`
	OwnerID    uuid.UUID
	Sealed     *signer.SealedMnemonic
	Mnemonic   string `json:"-"`
}

// CreatedOwner is a new owner and the master fingerprint of its dv-signer key.
type CreatedOwner struct {
	*models.Owner
	MasterFingerprint string
}

// Create creates a new owner, its dv-signer key and processing wallets in one transaction.
func (s *Service) Create(ctx context.Context, params CreateParams) (*CreatedOwner, error) {
	if err := s.validator.Struct(params); err != nil {
		return nil, fmt.Errorf("validation error: %w", err)
	}
	keyReq := signer.CreateKeyRequest{OwnerID: params.OwnerID, Sealed: params.Sealed}
	switch {
	case params.Sealed != nil:
		if params.OwnerID == uuid.Nil {
			return nil, ErrNoReservation
		}
		if params.Sealed.ImportKeyID == "" || len(params.Sealed.EncapsulatedKey) == 0 || len(params.Sealed.Blob) == 0 {
			return nil, ErrSealedMnemonic
		}
	case params.Mnemonic != "":
		if !bip39.IsMnemonicValid(params.Mnemonic) {
			return nil, fmt.Errorf("mnemonic is invalid")
		}
		keyReq.OwnerID = uuid.New()
		keyReq.Mnemonic = params.Mnemonic
	default:
		return nil, ErrSealedMnemonic
	}
	if err := s.checkNewOwner(ctx, params.ClientID, params.ExternalID); err != nil {
		return nil, err
	}

	created := &CreatedOwner{}
	err := pgx.BeginTxFunc(ctx, s.store.PSQLConn(), pgx.TxOptions{}, func(dbTx pgx.Tx) error {
		repo := s.store.Owners(repos.WithTx(dbTx))
		if params.Sealed != nil {
			if _, err := repo.TakeReservation(ctx, repo_owners.TakeReservationParams{
				ID: params.OwnerID, ClientID: params.ClientID, ExternalID: params.ExternalID,
			}); errors.Is(err, pgx.ErrNoRows) {
				return ErrNoReservation
			} else if err != nil {
				return fmt.Errorf("take reservation: %w", err)
			}
		}

		// the mnemonic is not stored: dv-signer keeps it
		owner, err := repo.CreateWithID(ctx, repo_owners.CreateWithIDParams{
			ID: keyReq.OwnerID, ExternalID: params.ExternalID, ClientID: params.ClientID,
		})
		if err != nil {
			return fmt.Errorf("create owner: %w", err)
		}
		created.Owner = owner

		// the owner's TOTP is enrolled in dv-signer (GetTwoFactorAuthData)

		// the key is created in dv-signer, the owner's account keys are stored:
		// wallet addresses are derived from them
		if created.MasterFingerprint, err = s.walletsSvc.AccountKeys().Create(ctx, dbTx, keyReq); err != nil {
			return fmt.Errorf("create account keys: %w", err)
		}

		// create processing wallets for all available blockchains
		for _, blockchain := range wconstants.AllBlockchains {
			createParams := wallets.CreateProcessingWalletParams{
				OwnerID:            created.ID,
				Blockchain:         blockchain,
				BoundAtKeyCreation: true,
			}

			if _, err := s.walletsSvc.Processing().Create(ctx, createParams, repos.WithTx(dbTx)); err != nil {
				return fmt.Errorf("create processing wallet: %w", err)
			}
		}

		return nil
	})
	if err != nil {
		if strings.Contains(err.Error(), "unique") {
			return nil, storecmn.ErrAlreadyExists
		}
		return nil, err
	}

	return created, nil
}

// checkNewOwner: the client exists and no owner has the external id.
func (s *Service) checkNewOwner(ctx context.Context, clientID uuid.UUID, externalID string) error {
	clientExists, err := s.store.Clients().ExistsByID(ctx, clientID)
	if err != nil {
		return fmt.Errorf("check client exists: %w", err)
	}
	if !clientExists {
		return ErrClientNotFound
	}
	exists, err := s.store.Owners().ExistsByExternalID(ctx, externalID)
	if err != nil {
		return fmt.Errorf("check external id: %w", err)
	}
	if exists {
		return ErrExternalIDExists
	}
	return nil
}
