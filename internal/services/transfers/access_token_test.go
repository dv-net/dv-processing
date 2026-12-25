package transfers

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	transferv1 "github.com/dv-net/dv-processing/api/processing/transfer/v1"
	"github.com/dv-net/dv-processing/pkg/walletsdk/tron"
	commonv1 "github.com/dv-net/dv-proto/gen/go/manager/common/v1"
)

func TestCreateTransferRequestOmitsAccessToken(t *testing.T) {
	const secret = "cloud-access-token"
	req := CreateTransferRequest{
		RequestID:   "request-1",
		TOTP:        "123456",
		AccessToken: secret,
	}

	raw, err := json.Marshal(req)
	require.NoError(t, err)
	require.NotContains(t, string(raw), secret)
	require.NotContains(t, string(raw), "123456")
	require.NotContains(t, string(raw), "access_token")
	require.NotContains(t, string(raw), "AccessToken")
}

func TestCreateRequestOmitsMissingAccessToken(t *testing.T) {
	req := &transferv1.CreateRequest{
		OwnerId:   "owner-1",
		RequestId: "request-1",
	}

	require.Empty(t, req.GetAccessToken())
}

func TestCloudDelegateCreateOrdersCarryAccessToken(t *testing.T) {
	const token = "cloud-access-token"
	orders := cloudDelegateCreateOrders(
		"TFromAddress",
		token,
		&tron.EstimateTransferWithExternalDelegateResourcesResponse{
			NeedToActivate: true,
			NeedResourcesToTransfer: tron.Resources{
				Bandwidth: decimal.NewFromInt(300),
				Energy:    decimal.NewFromInt(65000),
			},
		},
		time.Hour,
	)

	require.Len(t, orders, 3)
	require.Equal(t, commonv1.OrderType_ORDER_TYPE_TRON_ADDRESS_ACTIVATION, orders[0].OrderType)
	require.Equal(t, commonv1.OrderType_ORDER_TYPE_TRON_BANDWIDTH_DELEGATION, orders[1].OrderType)
	require.Equal(t, commonv1.OrderType_ORDER_TYPE_TRON_ENERGY_DELEGATION, orders[2].OrderType)
	for _, order := range orders {
		require.Equal(t, token, order.GetAccessToken())
		require.Equal(t, "TFromAddress", order.GetAddress())
	}
}

func TestCloudDelegateCreateOrdersSkipWhenNothingNeeded(t *testing.T) {
	orders := cloudDelegateCreateOrders(
		"TFromAddress",
		"",
		&tron.EstimateTransferWithExternalDelegateResourcesResponse{},
		time.Hour,
	)

	require.Empty(t, orders)
	require.NoError(t, ensureCloudDelegateAccessToken(orders, ""))
}

func TestEnsureCloudDelegateAccessTokenRequired(t *testing.T) {
	orders := cloudDelegateCreateOrders(
		"TFromAddress",
		"",
		&tron.EstimateTransferWithExternalDelegateResourcesResponse{
			NeedResourcesToTransfer: tron.Resources{
				Energy: decimal.NewFromInt(1),
			},
		},
		time.Hour,
	)

	require.Len(t, orders, 1)
	require.ErrorIs(t, ensureCloudDelegateAccessToken(orders, ""), errCloudDelegateAccessTokenRequired)
	require.NoError(t, ensureCloudDelegateAccessToken(orders, "cloud-access-token"))
}
