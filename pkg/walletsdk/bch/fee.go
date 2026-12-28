package bch

import (
	"context"
	"fmt"

	"github.com/shopspring/decimal"
)

// EstimateFeePerByte returns the current network fee rate in base units per byte
// estimated by the node. Returns zero if the node does not have enough data for the estimate yet.
func (t *BCH) EstimateFeePerByte(ctx context.Context) (decimal.Decimal, error) {
	perKB, err := t.node.EstimateFee(ctx)
	if err != nil {
		return decimal.Zero, fmt.Errorf("estimate fee: %w", err)
	}

	return feePerByte(perKB), nil
}

// MinRelayFeePerByte returns the lowest fee rate in base units per byte the node accepts into its mempool:
// the larger of the node relay fee and the current mempool minimum fee.
// Transactions paying less are rejected with "min relay fee not met".
func (t *BCH) MinRelayFeePerByte(ctx context.Context) (decimal.Decimal, error) {
	perKB, err := t.node.MinRelayFee(ctx)
	if err != nil {
		return decimal.Zero, err
	}

	return feePerByte(perKB), nil
}

// feePerByte converts coins per kilobyte to base units per byte
func feePerByte(perKB decimal.Decimal) decimal.Decimal {
	return perKB.Mul(decimal.NewFromInt(AssetDecimals)).Div(decimal.NewFromInt(1000))
}
