package escanner

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/dv-net/dv-processing/internal/constants"
	"github.com/dv-net/dv-processing/internal/models"
	"github.com/dv-net/dv-processing/internal/services/wallets"
	"github.com/dv-net/dv-processing/internal/taskmanager"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	transactionsv2 "github.com/dv-net/dv-proto/gen/go/eproxy/transactions/v2"
)

func TestPlanWebhook(t *testing.T) {
	live := webhookPlan{status: models.WebhookEventStatusWaitingConfirmations, sendWebhook: true, enqueueCheck: true}
	completed := webhookPlan{status: models.WebhookEventStatusCompleted, sendWebhook: true}
	checkOnly := webhookPlan{enqueueCheck: true}

	tests := []struct {
		name          string
		blockchain    wconstants.BlockchainType
		kind          models.WebhookKind
		confirmations uint64
		finalized     bool
		want          webhookPlan
	}{
		{"scanner tron deposit", wconstants.BlockchainTypeTron, models.WebhookKindDeposit, 1, false, live},
		{"scanner ignores confirmations", wconstants.BlockchainTypeTron, models.WebhookKindDeposit, 100000, false, live},
		{"backfill tron deposit", wconstants.BlockchainTypeTron, models.WebhookKindDeposit, 100000, true, completed},
		{"backfill btc transfer", wconstants.BlockchainTypeBitcoin, models.WebhookKindTransfer, 1000, true, completed},
		{"backfill evm transfer", wconstants.BlockchainTypeEthereum, models.WebhookKindTransfer, 1000, true, completed},
		{"backfill evm deposit keeps balance check", wconstants.BlockchainTypeEthereum, models.WebhookKindDeposit, 1000, true, checkOnly},
		{"backfill ton transfer waits for its hash", wconstants.BlockchainTypeTON, models.WebhookKindTransfer, 1000, true, checkOnly},
		{"backfill ton deposit", wconstants.BlockchainTypeTON, models.WebhookKindDeposit, 1000, true, completed},
		{"backfill without enough confirmations", wconstants.BlockchainTypeTron, models.WebhookKindDeposit, 1, true, live},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, planWebhook(tt.blockchain, tt.kind, tt.confirmations, tt.finalized))
		})
	}
}

func TestJobDedupeKey(t *testing.T) {
	ext1, ext2, ext3 := "wallet-1", "wallet-1", "wallet-2"
	base := taskmanager.WebhookWaitingConfirmationsArgs{
		Blockchain:  wconstants.BlockchainTypeTron,
		Hash:        "hash",
		Address:     "addr",
		WebhookKind: models.WebhookKindDeposit,
		OwnerID:     uuid.New(),
	}

	a, b, c := base, base, base
	a.ExternalWalletID = &ext1
	b.ExternalWalletID = &ext2 // same value, other pointer
	c.ExternalWalletID = &ext3

	require.Equal(t, newJobDedupeKey(a), newJobDedupeKey(b))
	require.NotEqual(t, newJobDedupeKey(a), newJobDedupeKey(c))
	require.NotEqual(t, newJobDedupeKey(a), newJobDedupeKey(base))
	require.NotNil(t, a.ExternalWalletID, "key must not mutate args")
}

func TestIsTONTopUp(t *testing.T) {
	owner, other := uuid.New(), uuid.New()
	known := map[string]*wallets.CheckWalletResult{
		"processing":       {OwnerID: owner, WalletType: constants.WalletTypeProcessing},
		"hot":              {OwnerID: owner, WalletType: constants.WalletTypeHot},
		"cold":             {OwnerID: owner, WalletType: constants.WalletTypeCold},
		"other-processing": {OwnerID: other, WalletType: constants.WalletTypeProcessing},
	}
	check := func(_ context.Context, _ wconstants.BlockchainType, address string) (*wallets.CheckWalletResult, error) {
		if res := known[address]; res != nil {
			return res, nil
		}
		return nil, wallets.ErrAddressNotFound
	}

	for _, tt := range []struct {
		from, to, asset string
		want            bool
	}{
		{"processing", "hot", "gram", true},
		{"processing", "hot", "0:b113a994b5024a16719f69139328eb759596c38a25f59028b146fecdc3621dfe", false},
		{"processing", "cold", "gram", false},
		{"other-processing", "hot", "gram", false},
		{"external", "hot", "gram", false},
		{"hot", "processing", "gram", false},
		{"", "hot", "gram", false},
	} {
		got, err := isTONTopUp(t.Context(), &transactionsv2.Event{AddressFrom: &tt.from, AddressTo: &tt.to, AssetIdentifier: &tt.asset}, check)
		require.NoError(t, err)
		require.Equal(t, tt.want, got, "%s -> %s %s", tt.from, tt.to, tt.asset)
	}
}
