package transfers

import (
	"context"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

func TestSmallestUnitsBitcoinLike(t *testing.T) {
	s := &Service{}
	for _, tc := range []struct {
		amount string
		want   string
	}{
		{"1", "100000000"},
		{"0.00000001", "1"},
		{"0.123456789", "12345679"}, // rounded up: the approval is the most the tx may send
	} {
		got, err := s.smallestUnits(context.Background(), wconstants.BlockchainTypeBitcoin, "btc", decimal.RequireFromString(tc.amount))
		require.NoError(t, err)
		require.Equal(t, tc.want, got.String(), tc.amount)
	}

	_, err := s.smallestUnits(context.Background(), wconstants.BlockchainTypeDogecoin, "doge", decimal.Zero)
	require.Error(t, err)
}
