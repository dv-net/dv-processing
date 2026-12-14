package wallets

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

const signerBindingsRetry = time.Minute

// syncSignerBindings registers in dv-signer the processing wallets it does not know for
// every owner linked to it: dv-signer signs payouts only from a bound processing wallet,
// and an EVM network enabled after the owner was created has no binding. While dv-signer
// is unavailable or locked the sync is retried; other errors are logged per owner.
func (s *Service) syncSignerBindings(ctx context.Context) {
	for {
		registered, failed, err := s.syncSignerBindingsOnce(ctx)
		switch {
		case err == nil:
			s.logger.Infow("dv-signer processing wallet bindings synced", "registered", registered, "failed_owners", failed)
			return
		case errors.Is(err, signer.ErrUnavailable):
			s.logger.Warnw("dv-signer is unavailable, processing wallet bindings will be synced later",
				"registered", registered, "retry_in", signerBindingsRetry, "error", err)
		default:
			s.logger.Errorw("sync dv-signer processing wallet bindings", "error", err)
			return
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(signerBindingsRetry):
		}
	}
}

// syncSignerBindingsOnce returns the number of registered bindings and of owners that
// failed for another reason than an unavailable signer (returned as the error).
func (s *Service) syncSignerBindingsOnce(ctx context.Context) (int, int, error) {
	owners, err := s.store.Wallets().Common().ListSignerKeyOwners(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("list owners linked to dv-signer: %w", err)
	}

	registered, failed := 0, 0
	for _, ownerID := range owners {
		if ctx.Err() != nil {
			return registered, failed, ctx.Err()
		}
		n, err := s.syncOwnerBindings(ctx, ownerID)
		registered += n
		switch {
		case err == nil:
		case errors.Is(err, signer.ErrUnavailable):
			return registered, failed, err
		default:
			failed++
			s.logger.Errorw("sync dv-signer processing wallet bindings of owner", "owner_id", ownerID, "error", err)
		}
	}
	return registered, failed, nil
}

func (s *Service) syncOwnerBindings(ctx context.Context, ownerID uuid.UUID) (int, error) {
	wallets, err := s.processingWallets.GetAllByOwnerID(ctx, ownerID)
	if err != nil {
		return 0, fmt.Errorf("get processing wallets: %w", err)
	}

	sequences := make(map[wconstants.BlockchainType]uint32, len(wallets))
	for _, w := range wallets {
		if w.Sequence < 0 {
			return 0, fmt.Errorf("processing wallet %s of %s has sequence %d", w.Address, w.Blockchain, w.Sequence)
		}
		sequences[w.Blockchain] = uint32(w.Sequence)
	}

	n, err := s.signer.SyncProcessingWallets(ctx, ownerID, sequences)
	if n > 0 {
		s.logger.Infow("processing wallets bound in dv-signer", "owner_id", ownerID, "registered", n)
	}
	return n, err
}
