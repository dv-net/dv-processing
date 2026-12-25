package wallets

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dv-net/dv-processing/internal/dispatcher"

	"github.com/dv-net/dv-processing/internal/config"
	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/store"
	"github.com/dv-net/dv-processing/pkg/valid"
	"github.com/dv-net/dv-processing/pkg/walletsdk"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	"github.com/dv-net/mx/logger"
	"github.com/google/uuid"
)

type Service struct {
	logger logger.Logger
	config *config.Config

	store store.IStore

	coldWallet        *ColdWallets
	hotWallets        *HotWallets
	processingWallets *ProcessingWallets
	accountKeys       *AccountKeys

	cacherInUse      atomic.Bool
	cacheLastLogTime atomic.Int64
	cacheReady       chan struct{}
	cacheReadyOnce   sync.Once

	sdk    *walletsdk.SDK
	signer signer.Signer
}

func New(
	logger logger.Logger,
	conf *config.Config,
	st store.IStore,
	publisher dispatcher.IService,
	sdk *walletsdk.SDK,
	sgn signer.Signer,
	signerKeys *SignerKeys,
	identity ed25519.PublicKey,
) *Service {
	vl := valid.New()
	accountKeys := newAccountKeys(st, sdk, sgn, signerKeys, identity)

	return &Service{
		logger:            logger,
		config:            conf,
		store:             st,
		sdk:               sdk,
		signer:            sgn,
		coldWallet:        newColdWallets(st, vl, sdk, sgn),
		hotWallets:        newHotWallets(conf, st, vl, accountKeys, publisher),
		processingWallets: newProcessingWallets(conf, st, vl, accountKeys),
		accountKeys:       accountKeys,
		cacheReady:        make(chan struct{}),
	}
}

// SDK
func (s *Service) SDK() *walletsdk.SDK { return s.sdk }

func (s *Service) Cold() *ColdWallets             { return s.coldWallet }
func (s *Service) Hot() *HotWallets               { return s.hotWallets }
func (s *Service) Processing() *ProcessingWallets { return s.processingWallets }
func (s *Service) AccountKeys() *AccountKeys      { return s.accountKeys }

// ColdList returns the owner's cold wallet list attested by dv-signer, nil if none.
func (s *Service) ColdList(ctx context.Context, ownerID uuid.UUID, blockchain wconstants.BlockchainType) (*signer.ColdList, error) {
	return s.coldWallet.List(ctx, ownerID, blockchain)
}

// Name
func (s *Service) Name() string { return "wallets" }

// Start
func (s *Service) Start(ctx context.Context) error {
	errCh := make(chan error, 1)
	go func() {
		errCh <- s.updateCacheWrapper(ctx, s.config.UseCacheForWallets)
	}()

	go func() {
		// first: the wallets of owners created before dv-signer can not be created or bound
		// until they are migrated
		s.migrateOwners(ctx)

		s.createMissingProcessingWallets(ctx)

		// after the missing processing wallets: they are registered when created
		s.syncSignerBindings(ctx)
	}()

	select {
	case <-ctx.Done():
		return nil
	case err := <-errCh:
		return err
	}
}

// createMissingProcessingWallets creates the processing wallets owners do not have yet, e.g. of
// TON enabled after they were created. While dv-signer is unavailable or locked it is retried;
// an owner that fails otherwise is logged and retried at the next start.
func (s *Service) createMissingProcessingWallets(ctx context.Context) {
	s.logger.Info("checking owners not created processing wallets")
	for {
		created, failed, err := s.createMissingProcessingWalletsOnce(ctx)
		switch {
		case err == nil:
			s.logger.Infow("checking not created wallets done", "created", created, "failed", failed)
			return
		case errors.Is(err, signer.ErrUnavailable):
			s.logger.Warnw("dv-signer is unavailable, missing processing wallets will be created later",
				"created", created, "retry_in", signerBindingsRetry, "error", err)
		default:
			s.logger.Errorw("failed to check not created wallets", "error", err)
			return
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(signerBindingsRetry):
		}
	}
}

// createMissingProcessingWalletsOnce returns the number of created wallets and of those that
// failed for another reason than an unavailable signer (returned as the error).
func (s *Service) createMissingProcessingWalletsOnce(ctx context.Context) (int, int, error) {
	missing, err := s.processingWallets.GetAllNotCreatedWallets(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("get all not created wallets: %w", err)
	}

	created, failed := 0, 0
	for _, wallet := range missing {
		if ctx.Err() != nil {
			return created, failed, ctx.Err()
		}
		_, err := s.processingWallets.Create(ctx, CreateProcessingWalletParams{
			OwnerID:    wallet.OwnerID,
			Blockchain: wconstants.BlockchainType(wallet.Blockchain),
		})
		switch {
		case err == nil:
			created++
		// ErrNoKey is an ErrUnavailable, but it is about this owner only: it is not migrated
		case errors.Is(err, signer.ErrUnavailable) && !errors.Is(err, signer.ErrNoKey):
			return created, failed, err
		default:
			failed++
			s.logger.Errorw("create missing processing wallet", "owner_id", wallet.OwnerID, "blockchain", wallet.Blockchain, "error", err)
		}
	}
	return created, failed, nil
}

// Stop
func (s *Service) Stop(_ context.Context) error { return nil }
