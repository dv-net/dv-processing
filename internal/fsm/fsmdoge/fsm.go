package fsmdoge

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dv-net/dv-processing/internal/signer"

	"github.com/ltcsuite/ltcd/btcjson"

	"github.com/dv-net/dv-processing/internal/config"
	"github.com/dv-net/dv-processing/internal/constants"
	"github.com/dv-net/dv-processing/internal/eproxy"
	"github.com/dv-net/dv-processing/internal/models"
	"github.com/dv-net/dv-processing/internal/services/baseservices"
	"github.com/dv-net/dv-processing/internal/store"
	"github.com/dv-net/dv-processing/internal/workflow"
	"github.com/dv-net/dv-processing/pkg/walletsdk/doge"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	"github.com/dv-net/mx/logger"
	"github.com/riverqueue/river"
	"github.com/shopspring/decimal"
)

type FSM struct {
	logger   logger.Logger
	config   *config.Config
	wf       *workflow.Workflow
	transfer *models.Transfer
	st       store.IStore

	doge *doge.Doge

	feePerByte    decimal.Decimal
	minUTXOAmount decimal.Decimal

	// services
	bs baseservices.IBaseServices
}

func NewFSM(
	l logger.Logger,
	conf *config.Config,
	st store.IStore,
	bs baseservices.IBaseServices,
	transfer *models.Transfer,
) (*FSM, error) {
	fsm := &FSM{
		logger:   l,
		config:   conf,
		st:       st,
		bs:       bs,
		doge:     bs.Doge(),
		transfer: transfer,
	}

	if conf.Blockchain.Dogecoin.Attributes.FeePerByte > 0 {
		fsm.feePerByte = decimal.NewFromInt(conf.Blockchain.Dogecoin.Attributes.FeePerByte)
	}

	if conf.Blockchain.Dogecoin.Attributes.MinUTXOAmount > 0 {
		fsm.minUTXOAmount = decimal.NewFromInt(conf.Blockchain.Dogecoin.Attributes.MinUTXOAmount)
	}

	// create a workflow
	fsm.wf = workflow.New(
		workflow.WithName("DOGECOIN FSM"),
		workflow.WithLogger(l),
		workflow.WithDebug(true),
		workflow.WithBeforeAllStepsFn(func(ctx context.Context, _ *workflow.Workflow, _ *workflow.Stage, _ *workflow.Step) error {
			if err := fsm.bs.Transfers().SetWorkflowSnapshot(ctx, fsm.transfer.ID, fsm.wf.GetSnapshot()); err != nil {
				return fmt.Errorf("set workflow snapshot: %w", err)
			}

			return nil
		}),
		workflow.WithAfterAllStepsFn(func(ctx context.Context, _ *workflow.Workflow, _ *workflow.Stage, _ *workflow.Step) error {
			if err := fsm.bs.Transfers().SetWorkflowSnapshot(ctx, fsm.transfer.ID, fsm.wf.GetSnapshot()); err != nil {
				return fmt.Errorf("set workflow snapshot: %w", err)
			}

			return nil
		}),
		workflow.WithAfterFn(func(ctx context.Context, _ *workflow.Workflow) error {
			if err := fsm.bs.Transfers().SetWorkflowSnapshot(ctx, fsm.transfer.ID, fsm.wf.GetSnapshot()); err != nil {
				return fmt.Errorf("set workflow snapshot: %w", err)
			}

			return nil
		}),
	).SetOnFailureFn(func(ctx context.Context, w *workflow.Workflow, err error) error {
		if err == nil {
			return nil
		}

		// dv-signer is locked or unreachable: nothing was signed, the transfer stays in
		// progress and the step runs again (the worker snoozes the job)
		if errors.Is(err, signer.ErrUnavailable) {
			return nil
		}

		if w.CurrentStage() != nil && w.CurrentStage().Name != stageAfterSending {
			return fsm.sendFailureEvent(ctx, w, err)
		}

		return nil
	})

	// set stages and steps for the workflow
	fsm.wf.SetStages([]*workflow.Stage{
		// before sending
		{
			Name: stageBeforeSending,
			Steps: []*workflow.Step{
				{
					Name: stepValidateRequest,
					Func: fsm.validateRequest,
				},
			},
		},
		// sending
		{
			Name: stageSending,
			Steps: []*workflow.Step{
				{
					Name: stepSending,
					Func: fsm.sendTransfer,
				},
			},
		},
		// after sending
		{
			Name: stageAfterSending,
			Steps: []*workflow.Step{
				{
					Name: stepWaitingInMempool,
					Func: fsm.waitingInMempool,
				},
				{
					Name: stepWaitingForTheFirstConfirmation,
					Func: fsm.waitingForTheFirstConfirmation,
				},
				{
					Name: stepWaitingConfirmations,
					Func: fsm.waitingConfirmations,
				},
				{
					Name: stepSendSuccessEvent,
					Func: fsm.sendSuccessEvent,
				},
			},
		},
	})

	// set snapshot for the workflow
	if err := fsm.wf.SetSnapshot(transfer.WorkflowSnapshot); err != nil {
		return nil, fmt.Errorf("set workflow snapshot for transfer %s: %w", transfer.ID.String(), err)
	}

	return fsm, nil
}

// Run executes the workflow.
func (s *FSM) Run(ctx context.Context) error {
	return s.wf.Run(
		constants.WithClientContext(ctx, s.transfer.ClientID),
	)
}

// validateRequest
func (s *FSM) validateRequest(ctx context.Context, _ *workflow.Workflow, _ *workflow.Stage, _ *workflow.Step) error {
	if len(s.transfer.FromAddresses) < 1 {
		return fmt.Errorf("at least one from address is required")
	}

	if len(s.transfer.ToAddresses) != 1 {
		return fmt.Errorf("required one to address")
	}

	// change of a transfer with amount is sent back to the single from address
	if !s.transfer.WholeAmount && len(s.transfer.FromAddresses) != 1 {
		return fmt.Errorf("only one from address is supported for transfer with amount")
	}

	// check destination: owner's cold / processing wallet or external address for withdrawals and refunds
	if err := s.bs.Wallets().ValidateTransferDestination(ctx, s.transfer); err != nil {
		return fmt.Errorf("validate transfer destination: %w", err)
	}

	return s.setTransferStatus(ctx, constants.TransferStatusProcessing)
}

// send transfer
func (s *FSM) sendTransfer(ctx context.Context, _ *workflow.Workflow, _ *workflow.Stage, _ *workflow.Step) error {
	if len(s.transfer.FromAddresses) < 1 {
		return fmt.Errorf("at least one from address is required")
	}

	if len(s.transfer.ToAddresses) != 1 {
		return fmt.Errorf("required one to address")
	}

	feePerByte, err := s.getFeePerByte()
	if err != nil {
		return err
	}

	toAddress := s.transfer.GetToAddress()

	// define a new transaction builder
	newTx := doge.NewTxBuilder(s.doge.WalletSDK.ChainParams())

	totalUTXOAmount, signInputs, err := s.processAddressesUTXOs(ctx, newTx, s.transfer.FromAddresses)
	if err != nil {
		return fmt.Errorf("get addresses utxo: %w", err)
	}

	if !totalUTXOAmount.IsPositive() {
		return fmt.Errorf("total utxo amount is less than or equal to zero: %s", totalUTXOAmount.String())
	}

	// If we withdraw all funds from addresses, then the return amount should be zero.
	// If we withdraw a specific amount, then we indicate this amount in the output, the rest, taking into account the commission,
	// is returned back to the first input. Otherwise, this entire amount will burn and go to the miners.
	var transferAmount, amountRemaining decimal.Decimal
	if s.transfer.WholeAmount {
		// transferAmount = totalUTXOAmount.Sub(fee)
		transferAmount = totalUTXOAmount
	} else {
		// amountRemaining = totalUTXOAmount.Sub(transferAmount.Sub(fee))
		transferAmount = s.transfer.Amount.Decimal.Mul(assetDecimals)
		amountRemaining = totalUTXOAmount.Sub(transferAmount)
	}

	s.logger.Infow("transfer data",
		"amount", totalUTXOAmount.String(),
		"fee_per_byte", feePerByte.String(),
		"min_utxo_amount", s.minUTXOAmount.String(),
		"transfer_amount", transferAmount.String(),
		"amount_remaining", amountRemaining.String(),
		"whole_amount", s.transfer.WholeAmount,
		"requested_amount", s.transfer.Amount.Decimal.String(),
		"requested_fee", s.transfer.Fee.Decimal.String(),
		"requested_fee_max", s.transfer.FeeMax.Decimal.String(),
	)

	if !transferAmount.IsPositive() {
		return fmt.Errorf(
			"transferAmount is not positive %s",
			transferAmount.Div(assetDecimals).String(),
		)
	}

	if amountRemaining.IsNegative() {
		return fmt.Errorf("amount remaining is negative: %s", amountRemaining.String())
	}

	txSizeData, err := s.addOutputsAndFee(newTx, toAddress, transferAmount, amountRemaining, feePerByte)
	if err != nil {
		return err
	}

	// sign the transaction through the signer: the outputs are the recipient and the change
	signedTx, err := s.signTx(ctx, newTx, signInputs, []string{toAddress, s.transfer.FromAddresses[0]})
	if err != nil {
		return err
	}

	s.logger.Infow("transaction data last",
		"tx_full_size", txSizeData.TxFullSize.String(),
		"tx_stripped_size", txSizeData.TxStrippedSize.String(),
		"weight", txSizeData.Weight.String(),
		"v_size", txSizeData.VSize.String(),
		"total_fee", txSizeData.TotalFee.String(),
		"result_value", signedTx.TxOut[0].Value,
	)

	if signedTx.TxOut[0].Value < 0 {
		return fmt.Errorf("result value is less than zero: %d", signedTx.TxOut[0].Value)
	}

	// update transfer and set tx hash
	s.transfer, err = s.bs.Transfers().SetTxHash(ctx, s.transfer.ID, signedTx.TxHash().String())
	if err != nil {
		return fmt.Errorf("set tx hash: %w", err)
	}

	stateData := map[string]any{
		"from":              s.transfer.FromAddresses,
		"to":                toAddress,
		"tx_full_size":      txSizeData.TxFullSize.String(),
		"tx_stripped_size":  txSizeData.TxStrippedSize.String(),
		"weight":            txSizeData.Weight.String(),
		"v_size":            txSizeData.VSize.String(),
		"total_fee":         txSizeData.TotalFee.String(),
		"fee_per_byte":      feePerByte.String(),
		"min_utxo_amount":   s.minUTXOAmount.String(),
		"transfer_amount":   transferAmount.String(),
		"amount_remaining":  amountRemaining.String(),
		"result_value":      signedTx.TxOut[0].Value,
		"whole_amount":      s.transfer.WholeAmount,
		"requested_amount":  s.transfer.Amount.Decimal.Mul(assetDecimals).String(),
		"requested_fee":     s.transfer.Fee.Decimal.String(),
		"requested_fee_max": s.transfer.FeeMax.Decimal.String(),
	}

	// refunds of the native coin pay the fee from the amount
	if s.transfer.FeeFromAmount() {
		sentAmount := decimal.NewFromInt(signedTx.TxOut[0].Value)
		stateData["refund"] = map[string]any{
			"amount":      s.transfer.Amount.Decimal.String(),
			"fee":         transferAmount.Sub(sentAmount).Div(assetDecimals).String(),
			"sent_amount": sentAmount.Div(assetDecimals).String(),
		}
	}

	// set state data
	if err := s.bs.Transfers().SetStateData(ctx, s.transfer.ID, stateData); err != nil {
		return fmt.Errorf("set state data: %w", err)
	}

	// broadcast_at is set before the broadcast: a failed refund which may be in the network
	// keeps the refunded deposit locked, so it cannot be refunded twice
	if err := s.bs.Transfers().SetBroadcastAt(ctx, s.transfer.ID); err != nil {
		return fmt.Errorf("set broadcast at: %w", err)
	}

	// send transaction
	ctx, cancel := context.WithTimeout(ctx, time.Minute*5)
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		_, err := s.doge.Node().SendRawTransaction(signedTx, false)
		if err != nil {
			err = fmt.Errorf("failed to send transaction [%s]: %w", signedTx.TxHash().String(), err)
		}
		errCh <- err
	}()

	select {
	case <-ctx.Done():
		return fmt.Errorf("send transaction timeout: %w", ctx.Err())
	case err := <-errCh:
		if err != nil {
			return s.handleSendError(ctx, err)
		}
	}

	return nil
}

// waitingInMempool
func (s *FSM) waitingInMempool(ctx context.Context, _ *workflow.Workflow, _ *workflow.Stage, _ *workflow.Step) error {
	txs, err := s.bs.EProxy().FindTransactions(ctx, wconstants.BlockchainTypeDogecoin, eproxy.FindTransactionsParams{
		Hash: &s.transfer.TxHash.String,
	})
	if err != nil {
		return err
	}

	if len(txs) == 0 {
		return workflow.NoConsoleError(river.JobSnooze(time.Second * 3))
	}

	if err := s.setTransferStatus(ctx, constants.TransferStatusInMempool); err != nil {
		return err
	}

	return nil
}

// waitingForTheFirstConfirmation
func (s *FSM) waitingForTheFirstConfirmation(ctx context.Context, _ *workflow.Workflow, _ *workflow.Stage, _ *workflow.Step) error {
	tx, err := s.bs.EProxy().GetTransactionInfo(ctx, wconstants.BlockchainTypeDogecoin, s.transfer.TxHash.String)
	if err != nil {
		if strings.Contains(err.Error(), "data not found") {
			return workflow.NoConsoleError(river.JobSnooze(time.Second * 5))
		}
		return fmt.Errorf("find transaction: %w", err)
	}

	if tx.Confirmations == 0 {
		delay := constants.ConfirmationsTimeout(wconstants.BlockchainTypeDogecoin, constants.GetMinConfirmations(wconstants.BlockchainTypeDogecoin)-1)
		return workflow.NoConsoleError(river.JobSnooze(delay))
	}

	if err := s.setTransferStatus(ctx, constants.TransferStatusUnconfirmed); err != nil {
		return err
	}

	return nil
}

// waitingConfirmations
func (s *FSM) waitingConfirmations(ctx context.Context, _ *workflow.Workflow, _ *workflow.Stage, _ *workflow.Step) error {
	tx, err := s.bs.EProxy().GetTransactionInfo(ctx, wconstants.BlockchainTypeDogecoin, s.transfer.TxHash.String)
	if err != nil {
		return fmt.Errorf("find transaction: %w", err)
	}

	delay := constants.ConfirmationsTimeout(wconstants.BlockchainTypeDogecoin, tx.Confirmations)
	minConfirmationsCount := constants.GetMinConfirmations(wconstants.BlockchainTypeDogecoin)
	if tx.Confirmations < minConfirmationsCount {
		return workflow.NoConsoleError(river.JobSnooze(delay))
	}

	return nil
}

// sendSuccessEvent
func (s *FSM) sendSuccessEvent(ctx context.Context, _ *workflow.Workflow, _ *workflow.Stage, _ *workflow.Step) error {
	if err := s.setTransferStatus(ctx, constants.TransferStatusCompleted); err != nil {
		return err
	}
	return nil
}

// handleSendError resets broadcast_at when the node explicitly rejected the transaction:
// it is not in the network and the transfer can be failed safely. On any other error
// (timeout, connection) the transaction may be in the network and broadcast_at is kept.
func (s *FSM) handleSendError(ctx context.Context, sendErr error) error {
	var rpcErr *btcjson.RPCError
	if !errors.As(sendErr, &rpcErr) {
		return sendErr
	}

	// the node already has the transaction
	if rpcErr.Code == btcjson.ErrRPCTxAlreadyInChain || strings.Contains(strings.ToLower(rpcErr.Message), "already in") {
		return nil
	}

	if err := s.bs.Transfers().ClearBroadcastAt(ctx, s.transfer.ID); err != nil {
		return fmt.Errorf("%w, clear broadcast at: %w", sendErr, err)
	}

	return sendErr
}
