package wallets

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/store"
	"github.com/dv-net/dv-processing/internal/store/repos"
	"github.com/dv-net/dv-processing/internal/store/repos/repo_wallets"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// SignerKeys links owners to their dv-signer keys (owner_signer_keys). A link never
// changes once written, so found links are cached.
type SignerKeys struct {
	store store.IStore
	cache sync.Map // uuid.UUID -> string
}

func NewSignerKeys(st store.IStore) *SignerKeys {
	return &SignerKeys{store: st}
}

// KeyID returns the dv-signer key of the owner or signer.ErrNoKey. It reads committed
// links only: an owner being created in an open transaction has none yet.
func (s *SignerKeys) KeyID(ctx context.Context, ownerID uuid.UUID) (string, error) {
	if v, ok := s.cache.Load(ownerID); ok {
		return v.(string), nil //nolint:forcetypeassert // only strings are stored
	}

	keyID, err := s.store.Wallets().Common().GetSignerKeyID(ctx, ownerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", signer.ErrNoKey
	}
	if err != nil {
		return "", fmt.Errorf("get signer key of owner %s: %w", ownerID, err)
	}

	s.cache.Store(ownerID, keyID)
	return keyID, nil
}

// link stores the owner's key in tx; a link to another key is refused.
func (s *SignerKeys) link(ctx context.Context, tx pgx.Tx, ownerID uuid.UUID, keyID string) error {
	repo := s.store.Wallets().Common(repos.WithTx(tx))
	if err := repo.CreateSignerKey(ctx, repo_wallets.CreateSignerKeyParams{OwnerID: ownerID, KeyID: keyID}); err != nil {
		return fmt.Errorf("link owner %s to signer key: %w", ownerID, err)
	}

	have, err := repo.GetSignerKeyID(ctx, ownerID)
	if err != nil {
		return fmt.Errorf("read signer key of owner %s: %w", ownerID, err)
	}
	if have != keyID {
		return fmt.Errorf("owner %s is linked to signer key %s, not %s", ownerID, have, keyID)
	}

	return nil
}
