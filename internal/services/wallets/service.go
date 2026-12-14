package wallets

import (
	"context"
	"crypto/ed25519"
	"sync"
	"sync/atomic"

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

		s.logger.Info("checking owners not created processing wallets")
		count, err := s.processingWallets.checkNotCreatedWallets(ctx)
		if err != nil {
			s.logger.Errorf("failed to check not created wallets: %s", err)
			return
		}
		s.logger.Infof("checking not created wallets done, new wallets count: %d", count)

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

// Stop
func (s *Service) Stop(_ context.Context) error { return nil }
