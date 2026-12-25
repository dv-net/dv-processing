package fsmton

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/shopspring/decimal"

	"github.com/dv-net/dv-processing/internal/models"
	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/store/repos"
	"github.com/dv-net/dv-processing/internal/store/repos/repo_transfer_transactions"
	"github.com/dv-net/dv-processing/internal/workflow"
	"github.com/dv-net/dv-processing/pkg/walletsdk/ton"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	transactionsv2 "github.com/dv-net/dv-proto/gen/go/eproxy/transactions/v2"
)

const (
	topUpTx    = models.TransferTransactionTypeSendBurnBaseAsset
	transferTx = models.TransferTransactionTypeTransfer
)

// stepTxTypes are the steps that send a message.
var stepTxTypes = map[string]models.TransferTransactionType{
	stepSendBaseAssetForBurn: topUpTx,
	stepSending:              transferTx,
}

// sentMessage is kept in the state data of the transfer under MessageStateKey: it is what
// the delivery is followed by. It is saved together with the system transaction.
type sentMessage struct {
	Hash       string    `json:"hash"`
	Seqno      uint32    `json:"seqno"`
	ValidUntil time.Time `json:"valid_until"`
	From       string    `json:"from"`
	// Amount in the asset, as a decimal number.
	Amount       string `json:"amount"`
	JettonWallet string `json:"jetton_wallet,omitempty"`
	Attempt      int    `json:"attempt"`
}

func messageStateKey(txType models.TransferTransactionType) string {
	return "ton_message_" + txType.String()
}

// message is a transfer to send: Transfer without the fields that depend on the wallet state.
type message struct {
	txType   models.TransferTransactionType
	from     string
	sequence int32
	sctx     signer.Context
	to       string
	// amount in the asset, units is the same in its smallest units
	amount decimal.Decimal
	units  *big.Int
	jetton *ton.JettonTransfer
}

// cost is what the wallet needs to send the message, in nanograms.
func (m message) cost() *big.Int {
	if m.jetton != nil {
		return ton.JettonTransferCost
	}
	return new(big.Int).Add(m.units, ton.TransferFee)
}

// systemTx returns the saved transaction of the transfer.
func (s *FSM) systemTx(ctx context.Context, txType models.TransferTransactionType) (*models.TransferTransaction, error) {
	txs, err := s.st.TransferTransactions().FindTransactionByType(ctx, s.transfer.ID, txType)
	if err != nil {
		return nil, fmt.Errorf("find system transactions: %w", err)
	}
	if len(txs) == 0 {
		return nil, nil //nolint:nilnil // nothing is sent
	}
	return txs[0], nil
}

func (s *FSM) savedMessage(ctx context.Context, txType models.TransferTransactionType) (*sentMessage, error) {
	data, err := s.bs.Transfers().GetStateData(ctx, s.transfer.ID)
	if err != nil {
		return nil, fmt.Errorf("get state data: %w", err)
	}
	raw, ok := data[messageStateKey(txType)]
	if !ok {
		return nil, nil //nolint:nilnil // nothing was sent
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("sent message: %w", err)
	}
	msg := new(sentMessage)
	if err := json.Unmarshal(b, msg); err != nil {
		return nil, fmt.Errorf("sent message: %w", err)
	}
	return msg, nil
}

// send signs the message, saves it and sends it to the network.
//
// It is saved before it is sent: if the result of the sending is unknown, the message is
// followed until it is executed or expires, and is never sent twice.
func (s *FSM) send(ctx context.Context, m message) error {
	from, err := ton.ParseAddress(m.from)
	if err != nil {
		return fmt.Errorf("from address: %w", err)
	}
	to, err := ton.ParseAddress(m.to)
	if err != nil {
		return fmt.Errorf("to address: %w", err)
	}

	sender := s.node.LockSender(from)
	defer sender.Unlock()

	account, err := s.node.Account(ctx, from)
	if err != nil {
		return err
	}
	if sender.Busy(account.Seqno) {
		s.logger.Debugw("ton wallet is busy", "transfer_id", s.transfer.ID, "address", m.from, "seqno", account.Seqno)
		return workflow.NoConsoleError(errors.Join(ton.ErrWalletBusy, river.JobSnooze(pollInterval)))
	}
	// the wallet silently skips a transfer it has not enough GRAM for
	if cost := m.cost(); account.Balance.Cmp(cost) < 0 {
		return fmt.Errorf("not enough %s on %s: balance %s, required %s", s.baseAsset(), m.from, fromNano(account.Balance), fromNano(cost))
	}

	prev, err := s.savedMessage(ctx, m.txType)
	if err != nil {
		return err
	}
	attempt := 1
	if prev != nil {
		attempt = prev.Attempt + 1
	}

	validUntil := time.Now().Add(ton.MessageTTL).Truncate(time.Second)
	body, err := ton.Transfer{
		WalletID: s.sdk.WalletID(), Seqno: account.Seqno, ValidUntil: validUntil,
		To: to, Amount: m.units, Jetton: m.jetton,
	}.Body()
	if err != nil {
		return fmt.Errorf("build message: %w", err)
	}

	signed, err := s.bs.Signer().SignTON(ctx, signer.TONRequest{
		Context: m.sctx, From: m.from, Sequence: uint32(m.sequence), UnsignedBody: body.ToBOC(), //nolint:gosec // sequences are not negative
	})
	if err != nil {
		return fmt.Errorf("sign message: %w", err)
	}
	hash, err := ton.CheckSigned(signed, body, from, account.PublicKey)
	if err != nil {
		return fmt.Errorf("sign message: %w", err)
	}

	saved := sentMessage{Hash: hash, Seqno: account.Seqno, ValidUntil: validUntil, From: m.from, Amount: m.amount.String(), Attempt: attempt}
	if m.jetton != nil {
		if saved.JettonWallet, err = s.sdk.NormalizeAddress(m.jetton.Wallet.RawString()); err != nil {
			return fmt.Errorf("jetton wallet: %w", err)
		}
	}

	s.logger.Infow("sending ton message", "transfer_id", s.transfer.ID, "type", m.txType, "from", m.from, "to", m.to,
		"amount", saved.Amount, "jetton_wallet", saved.JettonWallet, "seqno", saved.Seqno, "attempt", attempt, "hash", hash)

	systemTx, err := s.saveMessage(ctx, m.txType, saved)
	if err != nil {
		return err
	}

	sender.Sent(account.Seqno, validUntil)
	err = s.node.Send(ctx, signed)
	switch {
	case err == nil:
		return nil
	case !errors.Is(err, ton.ErrRejected):
		// it may be in the network: the next steps follow it
		s.logger.Warnw("the result of sending a ton message is unknown", "transfer_id", s.transfer.ID, "hash", hash, "error", err)
		return nil
	}

	sender.Sent(account.Seqno, time.Time{})
	if dropErr := s.dropMessage(ctx, systemTx); dropErr != nil {
		return fmt.Errorf("%w, forget the message: %w", err, dropErr)
	}
	// the wallet has executed another message meanwhile: this one is refused by its seqno
	if current, accountErr := s.node.Account(ctx, from); accountErr == nil && current.Seqno != account.Seqno {
		return workflow.NoConsoleError(errors.Join(err, river.JobSnooze(pollInterval)))
	}
	return err
}

func (s *FSM) saveMessage(ctx context.Context, txType models.TransferTransactionType, msg sentMessage) (*models.TransferTransaction, error) {
	var systemTx *models.TransferTransaction
	err := pgx.BeginTxFunc(ctx, s.st.PSQLConn(), pgx.TxOptions{}, func(dbTx pgx.Tx) error {
		if err := s.bs.Transfers().SetStateData(ctx, s.transfer.ID, map[string]any{messageStateKey(txType): msg}, repos.WithTx(dbTx)); err != nil {
			return fmt.Errorf("set state data: %w", err)
		}

		var err error
		systemTx, err = s.st.TransferTransactions(repos.WithTx(dbTx)).Create(ctx, repo_transfer_transactions.CreateParams{
			TransferID: s.transfer.ID,
			TxHash:     msg.Hash,
			TxType:     txType,
			Status:     models.TransferTransactionsStatusPending,
			Step:       s.wf.CurrentStep().Name,
		})
		if err != nil {
			return fmt.Errorf("create system transaction: %w", err)
		}

		if txType != transferTx {
			return nil
		}
		// a failed refund which may be in the network keeps the refunded deposit locked
		if err := s.bs.Transfers().SetBroadcastAt(ctx, s.transfer.ID, repos.WithTx(dbTx)); err != nil {
			return fmt.Errorf("set broadcast at: %w", err)
		}
		s.transfer, err = s.bs.Transfers().SetTxHash(ctx, s.transfer.ID, msg.Hash, repos.WithTx(dbTx))
		if err != nil {
			return fmt.Errorf("set tx hash: %w", err)
		}
		return nil
	})
	return systemTx, err
}

// dropMessage forgets a message that is not in the network and never will be.
func (s *FSM) dropMessage(ctx context.Context, systemTx *models.TransferTransaction) error {
	return pgx.BeginTxFunc(ctx, s.st.PSQLConn(), pgx.TxOptions{}, func(dbTx pgx.Tx) error {
		if err := s.st.TransferTransactions(repos.WithTx(dbTx)).Delete(ctx, systemTx.ID); err != nil {
			return fmt.Errorf("delete system transaction: %w", err)
		}
		if systemTx.TxType != transferTx {
			return nil
		}
		if err := s.bs.Transfers().ClearBroadcastAt(ctx, s.transfer.ID, repos.WithTx(dbTx)); err != nil {
			return fmt.Errorf("clear broadcast at: %w", err)
		}
		return nil
	})
}

// deliver follows the sent message until the recipient is credited. An expired message is
// sent again by resend.
func (s *FSM) deliver(ctx context.Context, txType models.TransferTransactionType, resend func(context.Context) error) error {
	msg, err := s.savedMessage(ctx, txType)
	if err != nil {
		return err
	}
	systemTx, err := s.systemTx(ctx, txType)
	if err != nil {
		return err
	}
	if systemTx == nil || msg == nil {
		return s.sendAgain(ctx, msg, resend)
	}

	wallet, err := ton.ParseAddress(msg.From)
	if err != nil {
		return fmt.Errorf("from address: %w", err)
	}
	follow := ton.SentMessage{Wallet: wallet, Hash: msg.Hash, Seqno: msg.Seqno, ValidUntil: msg.ValidUntil}
	if msg.JettonWallet != "" {
		jettonWallet, err := ton.ParseAddress(msg.JettonWallet)
		if err != nil {
			return fmt.Errorf("jetton wallet: %w", err)
		}
		follow.JettonWallet = &jettonWallet
	}

	delivery, err := s.node.Delivery(ctx, follow)
	if err != nil {
		return err
	}

	switch delivery.Status {
	case ton.DeliveryPending:
		return workflow.NoConsoleError(river.JobSnooze(pollInterval))

	case ton.DeliveryExpired:
		s.logger.Warnw("ton message has expired", "transfer_id", s.transfer.ID, "type", txType, "hash", msg.Hash, "attempt", msg.Attempt)
		if err := s.dropMessage(ctx, systemTx); err != nil {
			return err
		}
		return s.sendAgain(ctx, msg, resend)

	case ton.DeliveryFailed:
		return s.failDelivery(ctx, systemTx, delivery.Fee, delivery.Reason)
	}

	// the explorer keeps transactions by the hash of the message too
	tx, err := s.bs.EProxy().GetTransactionInfo(ctx, wconstants.BlockchainTypeTON, delivery.MessageHash)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			return workflow.NoConsoleError(river.JobSnooze(pollInterval))
		}
		return fmt.Errorf("get transaction info: %w", err)
	}

	fee := new(big.Int).Set(delivery.Fee)
	if recipientFee, err := decimal.NewFromString(tx.GetFee()); err == nil {
		fee.Add(fee, toNano(recipientFee))
	}

	asset := s.baseAsset()
	if txType == transferTx {
		asset = s.transfer.AssetIdentifier
	}
	if !credited(tx, asset) {
		return s.failDelivery(ctx, systemTx, fee, fmt.Sprintf("the recipient has refused it in transaction %s", tx.GetHash()))
	}

	return s.saveDelivery(ctx, systemTx, msg, asset, tx.GetHash(), fee)
}

// credited tells whether the transaction credits the asset. The status of the transaction
// is not enough: a contract may fail and still keep the GRAM it has got.
func credited(tx *transactionsv2.Transaction, asset string) bool {
	for _, ev := range tx.GetEvents() {
		if ev.GetType() == transactionsv2.EventType_EVENT_TYPE_TRANSFER &&
			ev.GetStatus() == transactionsv2.EventStatus_EVENT_STATUS_SUCCESS &&
			strings.EqualFold(ev.GetAssetIdentifier(), asset) {
			return true
		}
	}
	return false
}

// sendAgain sends the message that is not in the network. The step has already been
// passed, so an error of the sending fails the transfer here.
func (s *FSM) sendAgain(ctx context.Context, last *sentMessage, resend func(context.Context) error) error {
	if last != nil && last.Attempt >= maxAttempts {
		return newErrFailedTransfer(fmt.Errorf("the message has expired %d times without being executed", last.Attempt))
	}
	if err := resend(ctx); err != nil {
		if snooze := (*river.JobSnoozeError)(nil); errors.Is(err, signer.ErrUnavailable) || errors.As(err, &snooze) {
			return err
		}
		return newErrFailedTransfer(err)
	}
	return workflow.NoConsoleError(river.JobSnooze(pollInterval))
}

func (s *FSM) failDelivery(ctx context.Context, systemTx *models.TransferTransaction, fee *big.Int, reason string) error {
	if err := s.updateExpense(ctx, systemTx.TxHash, models.TransferTransactionsStatusFailed, decimal.Zero, fee); err != nil {
		return err
	}
	return newErrFailedTransfer(errors.New(reason))
}

// saveDelivery replaces the hash of the external message with the hash of the transaction
// that credits the recipient: it is the one the scanner reports and explorers show.
func (s *FSM) saveDelivery(ctx context.Context, systemTx *models.TransferTransaction, msg *sentMessage, asset, txHash string, fee *big.Int) error {
	nativeAmount := decimal.Zero
	if asset == s.baseAsset() {
		var err error
		if nativeAmount, err = decimal.NewFromString(msg.Amount); err != nil {
			return fmt.Errorf("amount: %w", err)
		}
	}

	return pgx.BeginTxFunc(ctx, s.st.PSQLConn(), pgx.TxOptions{}, func(dbTx pgx.Tx) error {
		if err := s.st.TransferTransactions(repos.WithTx(dbTx)).UpdateTxHash(ctx, systemTx.ID, txHash); err != nil {
			return fmt.Errorf("update hash of system transaction: %w", err)
		}
		if err := s.updateExpense(ctx, txHash, models.TransferTransactionsStatusConfirmed, nativeAmount, fee, repos.WithTx(dbTx)); err != nil {
			return err
		}
		if systemTx.TxType != transferTx {
			return nil
		}
		transfer, err := s.bs.Transfers().SetTxHash(ctx, s.transfer.ID, txHash, repos.WithTx(dbTx))
		if err != nil {
			return fmt.Errorf("set tx hash: %w", err)
		}
		s.transfer = transfer
		return nil
	})
}

func (s *FSM) updateExpense(ctx context.Context, txHash string, status models.TransferTransactionsStatus, amount decimal.Decimal, fee *big.Int, opts ...repos.Option) error {
	if err := s.st.TransferTransactions(opts...).UpdatePendingTxExpense(ctx, repo_transfer_transactions.UpdatePendingTxExpenseParams{
		NativeTokenAmount: amount,
		NativeTokenFee:    fromNano(fee),
		CurrentTxStatus:   status,
		TransferID:        s.transfer.ID,
		TxHash:            txHash,
	}); err != nil {
		return fmt.Errorf("update system transaction: %w", err)
	}
	return nil
}

func (s *FSM) baseAsset() string { return wconstants.BlockchainTypeTON.GetAssetIdentifier() }

func fromNano(v *big.Int) decimal.Decimal { return decimal.NewFromBigInt(v, -ton.AssetDecimals) }

func toNano(v decimal.Decimal) *big.Int { return v.Shift(ton.AssetDecimals).BigInt() }
