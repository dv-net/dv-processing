package taskmanager

import (
	"testing"

	transactionsv2 "github.com/dv-net/dv-proto/gen/go/eproxy/transactions/v2"
	"github.com/shopspring/decimal"
)

const (
	testHotAddr   = "0x1d1fa9162f9816f561673a2e1715071abca89b73"
	testOtherAddr = "0x4bfed9c0aca542095d6c661fbb6eddd31e15d1ef"
	testUSDT      = "0xdac17f958d2ee523a2206206994597c13d831ec7"
)

func ptr[T any](v T) *T { return &v }

func transferEvent(from, to, asset, value string, status transactionsv2.EventStatus) *transactionsv2.Event {
	return &transactionsv2.Event{
		Type:            ptr(transactionsv2.EventType_EVENT_TYPE_TRANSFER),
		Status:          ptr(status),
		AddressFrom:     ptr(from),
		AddressTo:       ptr(to),
		AssetIdentifier: ptr(asset),
		Value:           ptr(value),
	}
}

func TestBlockAssetOutflows(t *testing.T) {
	ok := transactionsv2.EventStatus_EVENT_STATUS_SUCCESS
	failed := transactionsv2.EventStatus_EVENT_STATUS_FAILED

	// Ethereum block 26526269: the hot wallet swept its balance out (tx 0xc33a…)
	// in the same block it received a 0.03 ETH deposit (tx 0x2f0f…).
	sweep := &transactionsv2.Transaction{
		AddressFrom: ptr(testHotAddr),
		Fee:         "0.000024090768366",
		Events:      []*transactionsv2.Event{transferEvent(testHotAddr, testOtherAddr, "eth", "0.094961550413605661", ok)},
	}
	deposit := &transactionsv2.Transaction{
		AddressFrom: ptr("0xd5ba1f6f30a529405d585d0f87ab7619cfcd16bf"),
		Fee:         "0.000045456574464",
		Events:      []*transactionsv2.Event{transferEvent("0xd5ba1f6f30a529405d585d0f87ab7619cfcd16bf", testHotAddr, "eth", "0.03", ok)},
	}
	failedSend := &transactionsv2.Transaction{
		AddressFrom: ptr(testHotAddr),
		Fee:         "0.00001",
		Events:      []*transactionsv2.Event{transferEvent(testHotAddr, testOtherAddr, "eth", "1", failed)},
	}
	tokenSend := &transactionsv2.Transaction{
		AddressFrom: ptr(testHotAddr),
		Fee:         "0.0002",
		Events:      []*transactionsv2.Event{transferEvent(testHotAddr, testOtherAddr, testUSDT, "50", ok)},
	}

	tests := []struct {
		name  string
		txs   []*transactionsv2.Transaction
		asset string
		want  string
	}{
		{"native sweep includes fee", []*transactionsv2.Transaction{sweep, deposit}, "eth", "0.094985641181971661"},
		{"native failed tx counts fee only", []*transactionsv2.Transaction{failedSend}, "eth", "0.00001"},
		{"native token tx counts its gas", []*transactionsv2.Transaction{tokenSend}, "eth", "0.0002"},
		{"token ignores gas", []*transactionsv2.Transaction{tokenSend, sweep}, testUSDT, "50"},
		{"inflows only", []*transactionsv2.Transaction{deposit}, "eth", "0"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := blockAssetOutflows(tt.txs, testHotAddr, tt.asset)
			if !got.Equal(decimal.RequireFromString(tt.want)) {
				t.Fatalf("got %s, want %s", got, tt.want)
			}
		})
	}
}

// TestBlockAssetOutflowsIncidentDelta replays the incident numbers through the
// verification formula: before the fix adjusted_delta was 0.029975909231634 < 0.03.
func TestBlockAssetOutflowsIncidentDelta(t *testing.T) {
	before := decimal.RequireFromString("0.094985641181971661")
	after := decimal.RequireFromString("0.03")
	expected := decimal.RequireFromString("0.03")

	outflows := blockAssetOutflows([]*transactionsv2.Transaction{{
		AddressFrom: ptr(testHotAddr),
		Fee:         "0.000024090768366",
		Events: []*transactionsv2.Event{transferEvent(testHotAddr, testOtherAddr, "eth", "0.094961550413605661",
			transactionsv2.EventStatus_EVENT_STATUS_SUCCESS)},
	}}, testHotAddr, "eth")

	if adjusted := after.Sub(before).Add(outflows); adjusted.LessThan(expected) {
		t.Fatalf("adjusted delta %s < expected %s", adjusted, expected)
	}
}
