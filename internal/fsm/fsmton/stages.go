package fsmton

import (
	"context"
	"fmt"

	"github.com/riverqueue/river"
	"github.com/shopspring/decimal"

	"github.com/dv-net/dv-processing/internal/constants"
	"github.com/dv-net/dv-processing/internal/fsm/signctx"
	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/workflow"
	"github.com/dv-net/dv-processing/pkg/walletsdk/ton"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	"github.com/dv-net/dv-processing/rpccode"
)

func (s *FSM) validateRequest(ctx context.Context, _ *workflow.Workflow, _ *workflow.Stage, _ *workflow.Step) error {
	if len(s.transfer.FromAddresses) != 1 {
		return fmt.Errorf("required one from address")
	}
	if len(s.transfer.ToAddresses) != 1 {
		return fmt.Errorf("required one to address")
	}
	if s.transfer.AssetIdentifier == "" {
		return fmt.Errorf("asset identifier is empty")
	}

	// owner's cold / processing wallet or external address for withdrawals and refunds
	if err := s.bs.Wallets().ValidateTransferDestination(ctx, s.transfer); err != nil {
		return fmt.Errorf("validate transfer destination: %w", err)
	}

	return s.setTransferStatus(ctx, constants.TransferStatusProcessing)
}

// sendBaseAssetForBurn sends GRAM from the processing wallet to the hot one, if it has not
// enough to pay for a jetton transfer.
func (s *FSM) sendBaseAssetForBurn(ctx context.Context, wf *workflow.Workflow, _ *workflow.Stage, _ *workflow.Step) error {
	skip := func() error {
		wf.State.SetNextStage(stageSending).SetNextStep(stepSending)
		return nil
	}

	switch s.transfer.WalletFromType {
	case constants.WalletTypeProcessing:
		return skip()
	case constants.WalletTypeHot:
	default:
		return fmt.Errorf("unsupported wallet type: %s", s.transfer.WalletFromType)
	}

	if s.transfer.AssetIdentifier == s.baseAsset() {
		return skip()
	}

	tx, err := s.systemTx(ctx, topUpTx)
	if err != nil {
		return err
	}
	if tx != nil {
		return nil // sent, the next step follows it
	}

	sent, err := s.topUp(ctx)
	if err != nil {
		return err
	}
	if !sent {
		return skip()
	}
	return nil
}

// topUp returns false if the hot wallet has enough GRAM.
func (s *FSM) topUp(ctx context.Context) (bool, error) {
	hot, err := ton.ParseAddress(s.transfer.GetFromAddress())
	if err != nil {
		return false, fmt.Errorf("from address: %w", err)
	}
	account, err := s.node.Account(ctx, hot)
	if err != nil {
		return false, err
	}

	if account.Balance.Cmp(ton.JettonTransferCost) >= 0 {
		return false, nil
	}
	// a deployed wallet pays for the transaction that credits it
	need := fromNano(ton.JettonTransferCost).Add(fromNano(ton.TransferFee)).Sub(fromNano(account.Balance))

	// refunds are paid by the hot wallet itself, the processing wallet must not top it up
	if s.transfer.IsRefund() {
		return false, fmt.Errorf("%w: %s balance %s, fee %s", rpccode.GetErrorByCode(rpccode.RPCCodeRefundInsufficientFee),
			s.baseAsset(), fromNano(account.Balance), fromNano(ton.JettonTransferCost))
	}

	processing, err := s.bs.Wallets().Processing().GetByBlockchain(ctx, s.transfer.OwnerID, wconstants.BlockchainTypeTON)
	if err != nil {
		return false, fmt.Errorf("get processing wallet: %w", err)
	}
	sctx, err := signctx.ToOwned(ctx, s.bs.Wallets(), s.transfer, wconstants.BlockchainTypeTON, signer.PurposeGasTopUp, s.transfer.GetFromAddress())
	if err != nil {
		return false, err
	}

	if err := s.send(ctx, message{
		txType: topUpTx, from: processing.Address, sequence: processing.Sequence, sctx: sctx,
		to: s.transfer.GetFromAddress(), amount: need, units: toNano(need),
	}); err != nil {
		return false, fmt.Errorf("send %s: %w", s.baseAsset(), err)
	}
	return true, nil
}

func (s *FSM) waitingTopUp(ctx context.Context, wf *workflow.Workflow, _ *workflow.Stage, _ *workflow.Step) error {
	// the hot wallet may have got GRAM from elsewhere while the top-up was expiring
	funded := false
	if err := s.deliver(ctx, topUpTx, func(ctx context.Context) error {
		sent, err := s.topUp(ctx)
		funded = err == nil && !sent
		return err
	}); err != nil && !funded {
		return err
	}

	// the explorer may be ahead of the node
	hot, err := ton.ParseAddress(s.transfer.GetFromAddress())
	if err != nil {
		return fmt.Errorf("from address: %w", err)
	}
	account, err := s.node.Account(ctx, hot)
	if err != nil {
		return err
	}
	if account.Balance.Cmp(ton.JettonTransferCost) < 0 {
		return workflow.NoConsoleError(river.JobSnooze(pollInterval))
	}

	wf.State.SetNextStage(stageSending).SetNextStep(stepSending)
	return nil
}

func (s *FSM) sending(ctx context.Context, _ *workflow.Workflow, _ *workflow.Stage, _ *workflow.Step) error {
	tx, err := s.systemTx(ctx, transferTx)
	if err != nil {
		return err
	}
	if tx != nil {
		s.logger.Infow("transaction already exists, skipping send", "tx_hash", tx.TxHash)
		return nil
	}
	return s.sendTransfer(ctx)
}

func (s *FSM) sendTransfer(ctx context.Context) error {
	from := s.transfer.GetFromAddress()
	wallet, err := ton.ParseAddress(from)
	if err != nil {
		return fmt.Errorf("from address: %w", err)
	}

	native := s.transfer.AssetIdentifier == s.baseAsset()
	amount := s.transfer.Amount.Decimal
	if s.transfer.WholeAmount {
		if amount, err = s.balance(ctx, wallet, native); err != nil {
			return err
		}
	}

	// whole amount transfers and refunds of GRAM pay the fee from the amount
	if native && (s.transfer.WholeAmount || s.transfer.FeeFromAmount()) {
		fee, requested := fromNano(ton.TransferFee), amount
		amount = amount.Sub(fee)
		if s.transfer.FeeFromAmount() {
			if err := s.saveRefundFee(ctx, requested, fee, amount); err != nil {
				return err
			}
		}
	}

	decimals, err := s.bs.EProxy().AssetDecimals(ctx, wconstants.BlockchainTypeTON, s.transfer.AssetIdentifier)
	if err != nil {
		return fmt.Errorf("get asset decimals: %w", err)
	}
	units := amount.Shift(int32(decimals)).Truncate(0) //nolint:gosec // token decimals are small
	if !units.IsPositive() {
		return fmt.Errorf("transfer amount %s is less than or equal to zero", amount)
	}

	sequence, err := s.bs.Wallets().GetSequenceByWalletType(ctx, s.transfer.WalletFromType, s.transfer.OwnerID, wconstants.BlockchainTypeTON, from)
	if err != nil {
		return fmt.Errorf("get sequence by wallet type: %w", err)
	}
	sctx, err := signctx.Transfer(ctx, s.bs.Wallets(), s.transfer, wconstants.BlockchainTypeTON)
	if err != nil {
		return err
	}

	msg := message{
		txType: transferTx, from: from, sequence: sequence, sctx: sctx,
		to: s.transfer.GetToAddress(), amount: amount, units: units.BigInt(),
	}
	if !native {
		if msg.jetton, err = s.jettonTransfer(ctx, wallet); err != nil {
			return err
		}
	}
	if err := s.send(ctx, msg); err != nil {
		return fmt.Errorf("send %s: %w", s.transfer.AssetIdentifier, err)
	}
	return nil
}

// jettonTransfer returns the jetton wallet of the sender and where the unspent GRAM goes:
// to the processing wallet, which has paid for the transfer. A refund is paid by the hot
// wallet itself.
func (s *FSM) jettonTransfer(ctx context.Context, wallet ton.Address) (*ton.JettonTransfer, error) {
	master, err := ton.ParseAddress(s.transfer.AssetIdentifier)
	if err != nil {
		return nil, fmt.Errorf("asset identifier: %w", err)
	}
	res := &ton.JettonTransfer{ResponseTo: wallet}
	if res.Wallet, err = s.node.JettonWallet(ctx, master, wallet); err != nil {
		return nil, err
	}
	if s.transfer.WalletFromType != constants.WalletTypeHot || s.transfer.IsRefund() {
		return res, nil
	}

	processing, err := s.bs.Wallets().Processing().GetByBlockchain(ctx, s.transfer.OwnerID, wconstants.BlockchainTypeTON)
	if err != nil {
		return nil, fmt.Errorf("get processing wallet: %w", err)
	}
	if res.ResponseTo, err = ton.ParseAddress(processing.Address); err != nil {
		return nil, fmt.Errorf("processing wallet: %w", err)
	}
	return res, nil
}

// balance of the asset of the transfer.
func (s *FSM) balance(ctx context.Context, wallet ton.Address, native bool) (decimal.Decimal, error) {
	if native {
		account, err := s.node.Account(ctx, wallet)
		if err != nil {
			return decimal.Zero, err
		}
		return fromNano(account.Balance), nil
	}
	balance, err := s.bs.EProxy().AddressBalance(ctx, s.transfer.GetFromAddress(), s.transfer.AssetIdentifier, wconstants.BlockchainTypeTON)
	if err != nil {
		return decimal.Zero, fmt.Errorf("get balance: %w", err)
	}
	return balance, nil
}

// saveRefundFee checks that the refund amount covers the network fee and saves the fee split to the state data
func (s *FSM) saveRefundFee(ctx context.Context, requested, fee, sent decimal.Decimal) error {
	if !sent.IsPositive() {
		return fmt.Errorf("%w: refund amount %s does not cover fee %s", rpccode.GetErrorByCode(rpccode.RPCCodeRefundInsufficientFee), requested, fee)
	}
	if err := s.bs.Transfers().SetStateData(ctx, s.transfer.ID, map[string]any{
		"refund": map[string]any{"amount": requested.String(), "fee": fee.String(), "sent_amount": sent.String()},
	}); err != nil {
		return fmt.Errorf("set state data: %w", err)
	}
	return nil
}

func (s *FSM) waitingForTheFirstConfirmation(ctx context.Context, _ *workflow.Workflow, _ *workflow.Stage, _ *workflow.Step) error {
	if err := s.deliver(ctx, transferTx, s.sendTransfer); err != nil {
		return err
	}
	return s.setTransferStatus(ctx, constants.TransferStatusUnconfirmed)
}

// waitingConfirmations waits for the blocks after the one that has credited the recipient.
// The delivery itself is checked and a masterchain block is final.
func (s *FSM) waitingConfirmations(ctx context.Context, _ *workflow.Workflow, _ *workflow.Stage, _ *workflow.Step) error {
	tx, err := s.bs.EProxy().GetTransactionInfo(ctx, wconstants.BlockchainTypeTON, s.transfer.TxHash.String)
	if err != nil {
		return fmt.Errorf("get transaction info: %w", err)
	}
	if required := constants.GetMinConfirmations(wconstants.BlockchainTypeTON); tx.GetConfirmations() < required {
		return workflow.NoConsoleError(river.JobSnooze(
			constants.ConfirmationsTimeoutWithRequired(wconstants.BlockchainTypeTON, required, tx.GetConfirmations()),
		))
	}
	return nil
}

func (s *FSM) sendSuccessEvent(ctx context.Context, _ *workflow.Workflow, _ *workflow.Stage, _ *workflow.Step) error {
	return s.setTransferStatus(ctx, constants.TransferStatusCompleted)
}
