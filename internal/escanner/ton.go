package escanner

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/shopspring/decimal"

	"github.com/dv-net/dv-processing/internal/constants"
	"github.com/dv-net/dv-processing/internal/models"
	"github.com/dv-net/dv-processing/internal/services/wallets"
	"github.com/dv-net/dv-processing/internal/services/webhooks/whevents"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	transactionsv2 "github.com/dv-net/dv-proto/gen/go/eproxy/transactions/v2"
)

type checkWalletFunc func(context.Context, wconstants.BlockchainType, string) (*wallets.CheckWalletResult, error)

// errNoTONBalanceChange stops the scanner: skipping the transaction would make the balance wrong for good.
var errNoTONBalanceChange = errors.New("the explorer returns no balance change of TON transactions, update the explorer and the explorer proxy")

// tonBalanceChange returns the change of the GRAM balance made by a transaction of a hot wallet,
// nil if there is nothing to report.
//
// A TON transaction belongs to one account and is the only thing that changes its balance: a
// transfer is a transaction of the sender and another one of the recipient. The events describe
// the recipient's side only, so fees, attached and returned amounts are not seen from them.
func tonBalanceChange(ctx context.Context, tx *transactionsv2.Transaction, checkWallet checkWalletFunc) (*createWebhookParams, error) {
	const blockchain = wconstants.BlockchainTypeTON

	data := tx.GetAdditionalData().GetTon()
	if data.GetAccount() == "" {
		return nil, fmt.Errorf("transaction %s: %w", tx.GetHash(), errNoTONBalanceChange)
	}

	wallet, err := checkWallet(ctx, blockchain, data.GetAccount())
	if errors.Is(err, wallets.ErrAddressNotFound) {
		return nil, nil //nolint:nilnil // not ours
	}
	if err != nil {
		return nil, fmt.Errorf("check wallet: %w", err)
	}
	if wallet.WalletType != constants.WalletTypeHot {
		return nil, nil //nolint:nilnil // only balances of hot wallets are calculated
	}

	if data.BalanceChange == nil || data.AccountFee == nil {
		return nil, fmt.Errorf("transaction %s: %w", tx.GetHash(), errNoTONBalanceChange)
	}
	amount, err := decimal.NewFromString(data.GetBalanceChange())
	if err != nil {
		return nil, fmt.Errorf("balance change of transaction %s: %w", tx.GetHash(), err)
	}

	// a deposit webhook reports the deposit and the fee of the transaction, which the wallet has paid
	deposited := false
	for _, event := range tx.GetEvents() {
		if !isTONDeposit(event, data.GetAccount()) {
			continue
		}
		deposit, err := decimal.NewFromString(event.GetValue())
		if err != nil {
			return nil, fmt.Errorf("event value of transaction %s: %w", tx.GetHash(), err)
		}
		amount = amount.Sub(deposit)
		deposited = true
	}
	if deposited {
		fee, err := decimal.NewFromString(tx.GetFee())
		if err != nil {
			return nil, fmt.Errorf("fee of transaction %s: %w", tx.GetHash(), err)
		}
		amount = amount.Add(fee)
	}
	if amount.IsZero() {
		return nil, nil //nolint:nilnil // a deposit, or a notification that is worth its fee
	}

	payload := &whevents.BalanceChangePayload{
		Blockchain:      blockchain,
		Hash:            tx.GetHash(),
		Address:         data.GetAccount(),
		ContractAddress: blockchain.GetAssetIdentifier(),
		Amount:          amount.String(),
		Fee:             data.GetAccountFee(),
		WalletType:      wallet.WalletType,
	}
	if tx.GetCreatedAt() != nil {
		payload.NetworkCreatedAt = tx.GetCreatedAt().AsTime()
	}
	if wallet.ExternalWalletID != nil {
		payload.ExternalWalletID = *wallet.ExternalWalletID
	}

	return &createWebhookParams{
		tx:            tx,
		whKind:        models.WebhookKindBalanceChange,
		checkResult:   *wallet,
		balanceChange: payload,
	}, nil
}

// isTONDeposit tells whether processTxEvents makes a deposit webhook of GRAM from the event.
func isTONDeposit(event *transactionsv2.Event, account string) bool {
	return event.GetType() == transactionsv2.EventType_EVENT_TYPE_TRANSFER &&
		(event.Status == nil || event.GetStatus() == transactionsv2.EventStatus_EVENT_STATUS_SUCCESS) &&
		strings.EqualFold(event.GetAssetIdentifier(), wconstants.BlockchainTypeTON.GetAssetIdentifier()) &&
		event.GetAddressTo() == account
}
