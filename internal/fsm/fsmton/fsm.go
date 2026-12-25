// Package fsmton sends GRAM and jettons.
//
// It differs from the EVM one in how a sent transaction is followed. A wallet gets an
// external message, which either is executed before valid_until or never is, so a lost
// message is sent again instead of failing the transfer. The transaction of the wallet
// does not prove the delivery: the value is credited, or returned, by later transactions,
// and the transfer is confirmed by the one that credits the recipient.
package fsmton

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/dv-net/mx/logger"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/dv-net/dv-processing/internal/constants"
	"github.com/dv-net/dv-processing/internal/models"
	"github.com/dv-net/dv-processing/internal/services/baseservices"
	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/store"
	"github.com/dv-net/dv-processing/internal/store/repos"
	"github.com/dv-net/dv-processing/internal/workflow"
	"github.com/dv-net/dv-processing/pkg/walletsdk/ton"
)

// node is a ton.Node.
type node interface {
	Account(ctx context.Context, wallet ton.Address) (*ton.Account, error)
	JettonWallet(ctx context.Context, master, owner ton.Address) (ton.Address, error)
	LockSender(wallet ton.Address) *ton.Sender
	Send(ctx context.Context, message []byte) error
	Delivery(ctx context.Context, m ton.SentMessage) (*ton.Delivery, error)
}

type FSM struct {
	logger   logger.Logger
	wf       *workflow.Workflow
	transfer *models.Transfer
	st       store.IStore
	bs       baseservices.IBaseServices
	node     node
	sdk      *ton.WalletSDK
}

func NewFSM(l logger.Logger, st store.IStore, bs baseservices.IBaseServices, transfer *models.Transfer) (*FSM, error) {
	if bs.Blockchains().TON == nil {
		return nil, errors.New("ton node is not initialized")
	}

	fsm := &FSM{
		logger:   l,
		st:       st,
		bs:       bs,
		node:     bs.Blockchains().TON,
		sdk:      bs.Wallets().SDK().TON,
		transfer: transfer,
	}

	saveSnapshot := func(ctx context.Context) error {
		if err := fsm.bs.Transfers().SetWorkflowSnapshot(ctx, fsm.transfer.ID, fsm.wf.GetSnapshot()); err != nil {
			return fmt.Errorf("set workflow snapshot: %w", err)
		}
		return nil
	}
	saveStep := func(ctx context.Context, _ *workflow.Workflow, _ *workflow.Stage, _ *workflow.Step) error {
		return saveSnapshot(ctx)
	}

	fsm.wf = workflow.New(
		workflow.WithName("ton fsm"),
		workflow.WithLogger(l),
		workflow.WithDebug(true),
		workflow.WithBeforeAllStepsFn(saveStep),
		workflow.WithAfterAllStepsFn(saveStep),
		workflow.WithAfterFn(func(ctx context.Context, _ *workflow.Workflow) error { return saveSnapshot(ctx) }),
	).SetOnFailureFn(fsm.onFailure)

	fsm.wf.SetStages([]*workflow.Stage{
		{
			Name: stageBeforeSending,
			Steps: []*workflow.Step{
				{Name: stepValidateRequest, Func: fsm.validateRequest},
				{Name: stepSendBaseAssetForBurn, Func: fsm.sendBaseAssetForBurn, BeforeFn: fsm.createTransferStepWh},
				{Name: stepWaitingSendBaseAssetForBurnConfirmations, Func: fsm.waitingTopUp},
			},
		},
		{
			Name:  stageSending,
			Steps: []*workflow.Step{{Name: stepSending, Func: fsm.sending}},
		},
		{
			Name: stageAfterSending,
			Steps: []*workflow.Step{
				{Name: stepWaitingForTheFirstConfirmation, Func: fsm.waitingForTheFirstConfirmation, BeforeFn: fsm.createTransferStepWh},
				{Name: stepWaitingConfirmations, Func: fsm.waitingConfirmations, BeforeFn: fsm.createTransferStepWh},
				{Name: stepSendSuccessEvent, Func: fsm.sendSuccessEvent},
			},
		},
	})

	if err := fsm.wf.SetSnapshot(transfer.WorkflowSnapshot); err != nil {
		return nil, fmt.Errorf("set workflow snapshot for transfer %s: %w", transfer.ID.String(), err)
	}

	return fsm, nil
}

// Run executes the workflow.
func (s *FSM) Run(ctx context.Context) error {
	return s.wf.Run(constants.WithClientContext(ctx, s.transfer.ClientID))
}

// onFailure fails the transfer or leaves it in progress to run the step again.
func (s *FSM) onFailure(ctx context.Context, w *workflow.Workflow, err error) error {
	if err == nil {
		return nil
	}

	fail := func() error {
		return pgx.BeginTxFunc(ctx, s.st.PSQLConn(), pgx.TxOptions{}, func(tx pgx.Tx) error {
			return s.sendFailureEvent(ctx, w, err, repos.WithTx(tx))
		})
	}

	if errors.Is(err, errFailedTransfer) {
		return fail()
	}

	// dv-signer is locked or unreachable, or the step waits: nothing was sent
	if snooze := (*river.JobSnoozeError)(nil); errors.Is(err, signer.ErrUnavailable) || errors.As(err, &snooze) {
		return nil
	}

	stage, step := w.CurrentStage(), w.CurrentStep()
	if stage == nil || step == nil || !slices.Contains(exitOnFailedSteps[stage.Name], step.Name) {
		return nil
	}

	// the message of the step may already be in the network: the next run follows it
	txType, sends := stepTxTypes[step.Name]
	if sends {
		tx, findErr := s.systemTx(ctx, txType)
		if findErr != nil || tx != nil {
			s.logger.Warnw("step failed after its transaction was saved, retrying",
				"transfer_id", s.transfer.ID, "step", step.Name, "error", err, "check_error", findErr)
			return nil
		}
	}

	return fail()
}
