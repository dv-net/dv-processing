package webhooks

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/dv-net/dv-processing/internal/models"
	"github.com/dv-net/dv-processing/internal/services/webhooks/whevents"
	"github.com/dv-net/dv-processing/internal/store/repos"
)

// BalanceChangeCreateParams returns create params for a balance change event.
func (s *Service) BalanceChangeCreateParams(ctx context.Context, ownerID uuid.UUID, payload whevents.BalanceChangePayload, opts ...repos.Option) (BatchCreateParams, error) {
	payload.Kind = models.WebhookKindBalanceChange
	payload.IsSystem = true

	raw, err := payload.RawMessage()
	if err != nil {
		return BatchCreateParams{}, fmt.Errorf("get raw message for payload: %w", err)
	}

	owner, err := s.ownersService.GetByID(ctx, ownerID, opts...)
	if err != nil {
		return BatchCreateParams{}, fmt.Errorf("get owner: %w", err)
	}

	return BatchCreateParams{
		Kind:     models.WebhookKindBalanceChange,
		Status:   models.WebhookStatusNew,
		Payload:  raw.Bytes(),
		ClientID: owner.ClientID,
	}, nil
}
