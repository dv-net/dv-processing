package escanner

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	"github.com/dv-net/dv-processing/internal/constants"
	"github.com/dv-net/dv-processing/internal/models"
	"github.com/dv-net/dv-processing/internal/services/wallets"
	"github.com/dv-net/dv-processing/pkg/utils"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	transactionsv2 "github.com/dv-net/dv-proto/gen/go/eproxy/transactions/v2"
)

const usdtMaster = "0:b113a994b5024a16719f69139328eb759596c38a25f59028b146fecdc3621dfe"

func tonTestCheckWallet(_ context.Context, _ wconstants.BlockchainType, address string) (*wallets.CheckWalletResult, error) {
	switch address {
	case "hot":
		return &wallets.CheckWalletResult{OwnerID: uuid.New(), WalletType: constants.WalletTypeHot, ExternalWalletID: utils.Pointer("ext")}, nil
	case "processing":
		return &wallets.CheckWalletResult{OwnerID: uuid.New(), WalletType: constants.WalletTypeProcessing}, nil
	}
	return nil, wallets.ErrAddressNotFound
}

func tonTestTx(account, change, fee string, events ...*transactionsv2.Event) *transactionsv2.Transaction {
	return &transactionsv2.Transaction{Hash: "hash", Fee: fee, Events: events, AdditionalData: &transactionsv2.AdditionalData{
		Ton: &transactionsv2.TonAdditionalDataFull{Account: account, BalanceChange: &change, AccountFee: &fee},
	}}
}

func tonTestEvent(kind transactionsv2.EventType, status transactionsv2.EventStatus, asset, to, value string) *transactionsv2.Event {
	return &transactionsv2.Event{Type: &kind, Status: &status, AssetIdentifier: &asset, AddressTo: &to, Value: &value}
}

func TestTONBalanceChange(t *testing.T) {
	const (
		transfer = transactionsv2.EventType_EVENT_TYPE_TRANSFER
		excess   = transactionsv2.EventType_EVENT_TYPE_EXCESS
		bounce   = transactionsv2.EventType_EVENT_TYPE_BOUNCE
		success  = transactionsv2.EventStatus_EVENT_STATUS_SUCCESS
		failed   = transactionsv2.EventStatus_EVENT_STATUS_FAILED
	)
	tests := []struct {
		name string
		tx   *transactionsv2.Transaction
		want string // empty: nothing to report
	}{
		{"deposit: the webhook has the fee", tonTestTx("hot", "0.9999", "0.0001", tonTestEvent(transfer, success, "gram", "hot", "1")), ""},
		{"deposit with something else", tonTestTx("hot", "0.7", "0.1", tonTestEvent(transfer, success, "gram", "hot", "1")), "-0.2"},
		{"sent: no events", tonTestTx("hot", "-0.0506", "0.0006"), "-0.0506"},
		{"unspent GRAM is returned", tonTestTx("hot", "0.0494", "0.0001", tonTestEvent(excess, success, "gram", "hot", "0.0495")), "0.0494"},
		{"refused payment is returned", tonTestTx("hot", "0.9", "0.0001", tonTestEvent(bounce, success, "gram", "hot", "0.9001")), "0.9"},
		{"failed deposit is not reported by a webhook", tonTestTx("hot", "-0.1", "0.1", tonTestEvent(transfer, failed, "gram", "hot", "1")), "-0.1"},
		{"a jetton is not GRAM", tonTestTx("hot", "-0.1", "0.1", tonTestEvent(transfer, success, usdtMaster, "hot", "5")), "-0.1"},
		{"a notification worth its fee", tonTestTx("hot", "0", "0.000000001"), ""},
		{"processing wallet", tonTestTx("processing", "-1", "0.1"), ""},
		{"not ours", tonTestTx("other", "-1", "0.1"), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tonBalanceChange(t.Context(), tt.tx, tonTestCheckWallet)
			require.NoError(t, err)
			if tt.want == "" {
				require.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			require.Equal(t, models.WebhookKindBalanceChange, got.whKind)
			require.Equal(t, tt.want, got.balanceChange.Amount)
			require.Equal(t, "hot", got.balanceChange.Address)
			require.Equal(t, "gram", got.balanceChange.ContractAddress)
			require.Equal(t, "ext", got.balanceChange.ExternalWalletID)
		})
	}
}

// The deposits without their fees and the reported changes add up to the balance of the wallet.
func TestTONBalanceChangeAddsUp(t *testing.T) {
	transfer, success := transactionsv2.EventType_EVENT_TYPE_TRANSFER, transactionsv2.EventStatus_EVENT_STATUS_SUCCESS
	txs := []*transactionsv2.Transaction{
		tonTestTx("hot", "0.05995", "0.00005", tonTestEvent(transfer, success, "gram", "hot", "0.06")), // top-up
		tonTestTx("hot", "0", "0.000000001"),      // notification of a jetton deposit
		tonTestTx("hot", "-0.050842", "0.000842"), // the jetton is sent
	}
	deposits, changes, balance := decimal.RequireFromString("0.06").Sub(decimal.RequireFromString("0.00005")), decimal.Zero, decimal.Zero
	reported := 0
	for _, tx := range txs {
		balance = balance.Add(decimal.RequireFromString(tx.GetAdditionalData().GetTon().GetBalanceChange()))
		got, err := tonBalanceChange(t.Context(), tx, tonTestCheckWallet)
		require.NoError(t, err)
		if got != nil {
			reported++
			changes = changes.Add(decimal.RequireFromString(got.balanceChange.Amount))
		}
	}
	require.Equal(t, 1, reported, "the sent jetton only")
	require.Equal(t, "0.009108", balance.String())
	require.Equal(t, balance.String(), deposits.Add(changes).String())
}

func TestTONBalanceChangeOldExplorer(t *testing.T) {
	old := &transactionsv2.Transaction{Hash: "hash", AdditionalData: &transactionsv2.AdditionalData{Ton: &transactionsv2.TonAdditionalDataFull{Account: "hot"}}}
	_, err := tonBalanceChange(t.Context(), old, tonTestCheckWallet)
	require.ErrorIs(t, err, errNoTONBalanceChange)

	_, err = tonBalanceChange(t.Context(), &transactionsv2.Transaction{Hash: "hash"}, tonTestCheckWallet)
	require.ErrorIs(t, err, errNoTONBalanceChange)

	old.AdditionalData.Ton.Account = "other"
	got, err := tonBalanceChange(t.Context(), old, tonTestCheckWallet)
	require.NoError(t, err)
	require.Nil(t, got, "transactions of others do not need it")
}
