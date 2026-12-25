package whevents

import (
	"bytes"
	"time"

	"github.com/dv-net/dv-processing/internal/constants"
	"github.com/dv-net/dv-processing/internal/models"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

// BalanceChangePayload reports how a transaction has changed the native balance of a hot wallet.
//
// The balance is the sum of the deposits of the native asset without their fees and of the amounts
// of these events. A transaction that only makes a deposit is not reported.
type BalanceChangePayload struct {
	Kind             models.WebhookKind        `json:"kind"`
	IsSystem         bool                      `json:"is_system"`
	Blockchain       wconstants.BlockchainType `json:"blockchain"`
	Hash             string                    `json:"hash"`
	NetworkCreatedAt time.Time                 `json:"network_created_at"`
	Address          string                    `json:"address"`
	ContractAddress  string                    `json:"contract_address"`
	// Amount is signed and does not include the deposit made by the same transaction and its fee:
	// they are reported by the deposit webhook
	Amount string `json:"amount"`
	// Fee is everything the network charged the wallet in the transaction, for information:
	// it must not be subtracted from Amount
	Fee              string               `json:"fee"`
	WalletType       constants.WalletType `json:"wallet_type"`
	ExternalWalletID string               `json:"external_wallet_id,omitempty"`
}

func (p BalanceChangePayload) RawMessage() (*bytes.Buffer, error) { return rawMessage(p) }
