package fsmevm

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/dv-net/dv-processing/internal/models"
	"github.com/dv-net/dv-processing/internal/store/repos/repo_transfer_transactions"
	trxv2 "github.com/dv-net/dv-proto/gen/go/eproxy/transactions/v2"

	"github.com/dv-net/dv-processing/internal/constants"
	"github.com/dv-net/dv-processing/internal/services/webhooks"
	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/store/repos"
	"github.com/dv-net/dv-processing/internal/workflow"
	"github.com/dv-net/dv-processing/pkg/utils"
	"github.com/dv-net/dv-processing/pkg/walletsdk/evm"
	"github.com/dv-net/dv-processing/pkg/walletsdk/evm/erc20"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/shopspring/decimal"
)

// sendFailureEvent
func (s *FSM) sendFailureEvent(ctx context.Context, w *workflow.Workflow, err error, repoOpts ...repos.Option) error {
	var stepName string
	if s.wf.CurrentStep() != nil {
		stepName = s.wf.CurrentStep().Name
	}

	params, err := s.bs.Webhooks().EventTransferStatusCreateParams(ctx, webhooks.EventTransferStatusCreateParamsData{
		TransferID:   s.transfer.ID,
		OwnerID:      s.transfer.OwnerID,
		Status:       constants.TransferStatusFailed,
		Step:         stepName,
		ErrorMessage: err.Error(),
	})
	if err != nil {
		return fmt.Errorf("get event transfer status create params: %w", err)
	}

	w.State.SetFailed(true).SetError(err)
	w.SetSkipError(true)

	if err := s.bs.Transfers().SetWorkflowSnapshot(ctx, s.transfer.ID, w.GetSnapshot(), repoOpts...); err != nil {
		return fmt.Errorf("set workflow snapshot: %w", err)
	}

	if err := s.bs.Webhooks().BatchCreate(ctx, []webhooks.BatchCreateParams{params}, repoOpts...); err != nil {
		return fmt.Errorf("create failed event: %w", err)
	}

	if err := s.bs.Transfers().SetStatus(ctx, s.transfer.ID, constants.TransferStatusFailed, repoOpts...); err != nil {
		return fmt.Errorf("set transfer status %s: %w", constants.TransferStatusFailed, err)
	}

	return nil
}

// setTransferStatus sets the transfer status.
func (s *FSM) setTransferStatus(ctx context.Context, status constants.TransferStatus, repoOpts ...repos.Option) error {
	var stepName string
	if s.wf.CurrentStep() != nil {
		stepName = s.wf.CurrentStep().Name
	}

	params, err := s.bs.Webhooks().EventTransferStatusCreateParams(ctx, webhooks.EventTransferStatusCreateParamsData{
		TransferID: s.transfer.ID,
		OwnerID:    s.transfer.OwnerID,
		Step:       stepName,
		Status:     status,
	})
	if err != nil {
		return fmt.Errorf("get event transfer status create params: %w", err)
	}

	if err := s.bs.Webhooks().BatchCreate(ctx, []webhooks.BatchCreateParams{params}, repoOpts...); err != nil {
		return fmt.Errorf("create failed event: %w", err)
	}

	if err := s.bs.Transfers().SetStatus(ctx, s.transfer.ID, status, repoOpts...); err != nil {
		return fmt.Errorf("set transfer status %s: %w", status, err)
	}

	return nil
}

// createTransferStepWh create wh with changed transfer step
func (s *FSM) createTransferStepWh(ctx context.Context, step *workflow.Step) error {
	params, err := s.bs.Webhooks().EventTransferStatusCreateParams(ctx, webhooks.EventTransferStatusCreateParamsData{
		TransferID: s.transfer.ID,
		OwnerID:    s.transfer.OwnerID,
		Status:     s.transfer.Status,
		Step:       step.Name,
	})
	if err != nil {
		return fmt.Errorf("get event transfer status create params: %w", err)
	}

	if err := s.bs.Webhooks().BatchCreate(ctx, []webhooks.BatchCreateParams{params}); err != nil {
		return fmt.Errorf("create failed event: %w", err)
	}

	return nil
}

// txSentAt returns the time the transaction was broadcast: the creation of its system transaction,
// which is saved right before the broadcast. Falls back to the transfer creation time.
func (s *FSM) txSentAt(ctx context.Context, txHash string) (time.Time, error) {
	txs, err := s.st.TransferTransactions().GetAllByTransfer(ctx, s.transfer.ID)
	if err != nil {
		return time.Time{}, fmt.Errorf("get transfer transactions: %w", err)
	}

	for _, tx := range txs {
		if strings.EqualFold(tx.TxHash, txHash) && tx.CreatedAt.Valid {
			return tx.CreatedAt.Time, nil
		}
	}

	return s.transfer.CreatedAt.Time, nil
}

func (s *FSM) ensureTxInBlockchain(ctx context.Context, txHash string) error {
	// get transaction info
	sentAt, err := s.txSentAt(ctx, txHash)
	if err != nil {
		return err
	}

	tx, err := s.bs.EProxy().GetTransactionInfo(ctx, s.transfer.Blockchain, txHash)
	if err != nil {
		if time.Since(sentAt) > 1*time.Hour {
			if err = s.updateSystemTransactionStatus(ctx, tx, models.TransferTransactionsStatusFailed); err != nil {
				return newErrFailedTransfer(err)
			}

			return newErrFailedTransfer(fmt.Errorf("transaction %s not found in the blockchain after 1 hour: %w", txHash, err))
		}

		if strings.Contains(err.Error(), "not found") {
			return workflow.NoConsoleError(river.JobSnooze(time.Second))
		}

		return fmt.Errorf("get transaction info: %w", err)
	}

	if tx.GetStatus() != "success" {
		if err = s.updateSystemTransactionStatus(ctx, tx, models.TransferTransactionsStatusFailed); err != nil {
			return newErrFailedTransfer(err)
		}

		return newErrFailedTransfer(fmt.Errorf("transaction status is %s", tx.GetStatus()))
	}

	// if transaction is not confirmed, snooze the job
	if tx.Confirmations < 1 {
		return workflow.NoConsoleError(river.JobSnooze(
			constants.ConfirmationsTimeoutWithRequired(s.transfer.Blockchain, 1, tx.Confirmations),
		))
	}

	if err = s.updateSystemTransactionStatus(ctx, tx, models.TransferTransactionsStatusUnconfirmed); err != nil {
		return newErrFailedTransfer(err)
	}

	return nil
}

func (s *FSM) checkTransactionConfirmations(ctx context.Context, txHash string, confirmationsCount uint64) error {
	// get transaction info
	tx, err := s.bs.EProxy().GetTransactionInfo(ctx, s.evm.Blockchain(), txHash)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			return workflow.NoConsoleError(river.JobSnooze(time.Second * 2))
		}
		return fmt.Errorf("get transaction info: %w", err)
	}

	if tx.GetStatus() != "success" {
		if err = s.updateSystemTransactionStatus(ctx, tx, models.TransferTransactionsStatusFailed); err != nil {
			return fmt.Errorf("update system transaction expenses: %w", err)
		}

		return newErrFailedTransfer(fmt.Errorf("transaction status is not success: %s", tx.GetStatus()))
	}

	// if transaction is not confirmed, snooze the job
	if tx.Confirmations < confirmationsCount {
		if err = s.updateSystemTransactionStatus(ctx, tx, models.TransferTransactionsStatusUnconfirmed); err != nil {
			return fmt.Errorf("update system transaction expenses: %w", err)
		}

		return workflow.NoConsoleError(river.JobSnooze(
			constants.ConfirmationsTimeoutWithRequired(s.evm.Blockchain(), confirmationsCount, tx.Confirmations),
		))
	}

	return s.updateSystemTransactionStatus(ctx, tx, models.TransferTransactionsStatusConfirmed)
}

// getBalance returns the balance of the address.
// First tries to get from explorer-proxy, falls back to node if explorer fails.
func (s *FSM) getBalance(ctx context.Context, address string, assetIdentifier string) (decimal.Decimal, error) {
	// Try explorer-proxy first
	balance, err := s.bs.EProxy().AddressBalance(ctx, address, assetIdentifier, s.evm.Blockchain())
	if err != nil {
		// If explorer-proxy fails (502, timeout, etc), fallback to node
		s.logger.Warnw("explorer-proxy balance check failed, falling back to node", "error", err, "address", address)
		return s.getBalanceFromNode(ctx, address, assetIdentifier)
	}

	return balance, nil
}

// getBalanceFromNode gets balance directly from Ethereum node
func (s *FSM) getBalanceFromNode(ctx context.Context, address string, assetIdentifier string) (decimal.Decimal, error) {
	addr := common.HexToAddress(address)

	// Check if it's native token (ETH) or ERC20
	if assetIdentifier == s.evm.Blockchain().GetAssetIdentifier() {
		// Get ETH balance
		balance, err := s.evm.Node().BalanceAt(ctx, addr, nil)
		if err != nil {
			return decimal.Zero, fmt.Errorf("get eth balance from node: %w", err)
		}

		// Convert wei to ether
		balanceDecimal := decimal.NewFromBigInt(balance, 0)
		etherBalance := balanceDecimal.Div(decimal.NewFromInt(1e18))
		return etherBalance, nil
	}

	// For ERC20 tokens, use contract call
	contractAddr := common.HexToAddress(assetIdentifier)
	caller, err := erc20.NewERC20Caller(contractAddr, s.evm.Node())
	if err != nil {
		return decimal.Zero, fmt.Errorf("create erc20 caller: %w", err)
	}

	balance, err := caller.BalanceOf(nil, addr)
	if err != nil {
		return decimal.Zero, fmt.Errorf("get erc20 balance from node: %w", err)
	}

	// Get decimals
	decimals, err := s.getAssetDecimals(ctx, assetIdentifier)
	if err != nil {
		return decimal.Zero, fmt.Errorf("get asset decimals: %w", err)
	}

	// Convert to decimal with proper decimals
	balanceDecimal := decimal.NewFromBigInt(balance, 0)
	divisor := decimal.NewFromInt(10).Pow(decimal.NewFromInt(decimals))
	return balanceDecimal.Div(divisor), nil
}

func (s *FSM) getAssetDecimals(ctx context.Context, assetIdentifier string) (int64, error) {
	return s.bs.EProxy().AssetDecimals(ctx, s.evm.Blockchain(), assetIdentifier)
}

// sender is the wallet a transaction is sent from.
type sender struct {
	address  string
	sequence uint32
}

// newSender returns the sender of the wallet with the given address and sequence.
func newSender(address string, sequence int32) sender {
	return sender{address: address, sequence: uint32(sequence)} //nolint:gosec
}

// signTx signs tx through the signer. The result is checked to be the same transaction
// signed by the sender: the signer must not change what processing built.
func (s *FSM) signTx(ctx context.Context, sctx signer.Context, from sender, tx *types.Transaction) (*types.Transaction, error) {
	fromAddress := common.HexToAddress(from.address)

	signedTx, err := s.bs.Signer().SignEVM(ctx, signer.EVMRequest{
		Context:  sctx,
		From:     fromAddress,
		Sequence: from.sequence,
		Tx:       tx,
	})
	if err != nil {
		return nil, fmt.Errorf("sign transaction: %w", err)
	}

	txSigner := types.LatestSignerForChainID(tx.ChainId())
	if txSigner.Hash(signedTx) != txSigner.Hash(tx) {
		return nil, fmt.Errorf("sign transaction: signed transaction differs from the built one")
	}

	signedBy, err := types.Sender(txSigner, signedTx)
	if err != nil {
		return nil, fmt.Errorf("sign transaction: recover sender: %w", err)
	}

	if signedBy != fromAddress {
		return nil, fmt.Errorf("sign transaction: signed by %s, expected %s", signedBy.Hex(), fromAddress.Hex())
	}

	return signedTx, nil
}

// sendBaseAsset allows to send base asset berween wallets.
//
// Important: Amount in evm. You can use non-integer values, for example, 0.0001 evm. Amount will be converted to WEI automatically.
func (s *FSM) sendBaseAsset(ctx context.Context, sctx signer.Context, from sender, toAddress string, amount decimal.Decimal, estimateResult *evm.EstimateTransferResult) (*types.Transaction, map[string]any, error) {
	if toAddress == "" {
		return nil, nil, fmt.Errorf("to address is not valid")
	}

	if !amount.IsPositive() {
		return nil, nil, fmt.Errorf("amount must be greater than 0")
	}

	amountWei := evm.NewUnit(amount, evm.EtherUnitEther).Value(evm.EtherUnitWei)

	// get chain id
	chainID, err := s.evm.Node().ChainID(ctx)
	if err != nil {
		return nil, nil, err
	}

	// get nonce
	nonce, err := s.evm.Node().PendingNonceAt(ctx, common.HexToAddress(from.address))
	if err != nil {
		return nil, nil, err
	}

	// A plain EOA recipient needs only the intrinsic transfer cost. A recipient
	// that runs code on receive — a contract, or an EOA with an EIP-7702
	// delegation — needs more, so size the limit from the estimate (which for a
	// native transfer is already padded and never below the intrinsic base).
	// Only bump when the recipient actually has code, so gas funding transfers to
	// our own wallets keep the tight intrinsic limit.
	gasLimit := evm.GasLimitByBlockchain(s.evm.Blockchain())
	recipientCode, err := s.evm.Node().CodeAt(ctx, common.HexToAddress(toAddress), nil)
	if err != nil {
		return nil, nil, fmt.Errorf("get recipient code: %w", err)
	}
	if len(recipientCode) > 0 {
		if g := estimateResult.EstimateGasAmount.BigInt().Uint64(); g > gasLimit {
			gasLimit = g
		}
	}

	s.logger.Infow(
		s.stringForBaseAsset("sending %s"),
		"from", from.address,
		"to", toAddress,
		s.stringForBaseAsset("amount_%s"), amount.String(),
		"amount_wei", amountWei.String(),
		"chain_id", chainID,
		"nonce", nonce,
		"gas_limit", gasLimit,
		"max_fee_per_gas", estimateResult.Estimate.MaxFeePerGas.String(),
		"gas_tip_cap", estimateResult.GasTipCap.String(),
		"total_fee", estimateResult.TotalFeeAmount,
		s.stringForBaseAsset("total_fee_%s"), evm.NewUnit(estimateResult.TotalFeeAmount, evm.EtherUnitWei).Value(evm.EtherUnitEther).String(),
		"purpose", sctx.Purpose.String(),
	)

	tx := newNativeTransferTx(chainID, nonce, gasLimit, estimateResult, common.HexToAddress(toAddress), amountWei.BigInt())

	signedTx, err := s.signTx(ctx, sctx, from, tx)
	if err != nil {
		return nil, nil, err
	}

	stateData := map[string]any{
		s.stringForBaseAsset("amount_%s"): amount.String(),
		"amount_wei":                      amountWei.String(),
		"nonce":                           nonce,
		"gas_limit":                       gasLimit,
		"estimated_data":                  estimateResult,
	}

	if err = s.broadcast(ctx, signedTx); err != nil {
		return nil, nil, err
	}

	return signedTx, stateData, nil
}

func (s *FSM) sendERC20(ctx context.Context, sctx signer.Context, from sender, contractAddress string, toAddress string, amount decimal.Decimal, decimals int64, estimateResult *evm.EstimateTransferResult) (*types.Transaction, map[string]any, error) {
	if contractAddress == s.evm.Blockchain().GetAssetIdentifier() || contractAddress == "" {
		return nil, nil, fmt.Errorf("contract address is not valid")
	}

	if toAddress == "" {
		return nil, nil, fmt.Errorf("to address is not valid")
	}

	if !amount.IsPositive() {
		return nil, nil, fmt.Errorf("amount must be greater than 0")
	}

	amount = amount.Mul(decimal.NewFromInt(1).Mul(decimal.NewFromInt(10).Pow(decimal.NewFromInt(decimals))))

	// get chain id
	chainID, err := s.evm.Node().ChainID(ctx)
	if err != nil {
		return nil, nil, err
	}

	// get nonce
	nonce, err := s.evm.Node().PendingNonceAt(ctx, common.HexToAddress(from.address))
	if err != nil {
		return nil, nil, err
	}

	gasLimit := estimateResult.EstimateGasAmount.BigInt().Uint64()

	s.logger.Infow(
		"sending erc20",
		"from", from.address,
		"to", toAddress,
		"contract", contractAddress,
		"amount", amount.String(),
		"decimals", decimals,
		"nonce", nonce,
		"max_fee_per_gas", estimateResult.Estimate.MaxFeePerGas.String(),
		"gas_limit", gasLimit,
		"gas_tip_cap", estimateResult.GasTipCap.String(),
		"purpose", sctx.Purpose.String(),
	)

	stateData := map[string]any{
		"contract_address": contractAddress,
		"amount":           amount,
		"decimals":         decimals,
		"nonce":            strconv.FormatUint(nonce, 10),
		"max_fee_per_gas":  estimateResult.Estimate.MaxFeePerGas.String(),
		"gas_limit":        gasLimit,
		"gas_tip_cap":      estimateResult.GasTipCap.String(),
		"estimated_data":   estimateResult,
	}

	tx, err := newERC20TransferTx(chainID, nonce, gasLimit, estimateResult, common.HexToAddress(contractAddress), common.HexToAddress(toAddress), amount.BigInt())
	if err != nil {
		return nil, nil, fmt.Errorf("create transfer tx: %w", err)
	}

	// the transaction is broadcast after its system transaction is saved
	signedTx, err := s.signTx(ctx, sctx, from, tx)
	if err != nil {
		return nil, nil, err
	}

	if err = s.broadcast(ctx, signedTx); err != nil {
		return nil, nil, err
	}

	return signedTx, stateData, nil
}

func (s *FSM) stringForBaseAsset(template string) string {
	return fmt.Sprintf(template, s.evm.Blockchain().GetAssetIdentifier())
}

// broadcast saves the pending system transaction and only then sends the signed transaction.
//
// The system transaction is committed before the broadcast: if the process fails after the broadcast,
// the record exists, the sending step is retried instead of failing the transfer (see the failure
// handler of the workflow) and the transaction is never sent twice (see sending).
//
// For the transfer transaction itself broadcast_at is set as well: a failed refund which may be
// in the network keeps the refunded deposit locked.
func (s *FSM) broadcast(ctx context.Context, signedTx *types.Transaction) error {
	isTransferTx := s.wf.CurrentStep() != nil && s.wf.CurrentStep().Name == stepSending

	var systemTx *models.TransferTransaction
	if err := pgx.BeginTxFunc(ctx, s.st.PSQLConn(), pgx.TxOptions{}, func(dbTx pgx.Tx) error {
		var err error
		systemTx, err = s.initPendingSystemTransaction(ctx, signedTx.Hash().Hex(), dbTx)
		if err != nil {
			return fmt.Errorf("create system transaction: %w", err)
		}

		if isTransferTx {
			if err := s.bs.Transfers().SetBroadcastAt(ctx, s.transfer.ID, repos.WithTx(dbTx)); err != nil {
				return fmt.Errorf("set broadcast at: %w", err)
			}
		}

		return nil
	}); err != nil {
		return err
	}

	sendErr := s.evm.Node().SendTransaction(ctx, signedTx)
	if sendErr == nil {
		return nil
	}

	// the node already has the transaction in the mempool
	if strings.Contains(strings.ToLower(sendErr.Error()), "already known") {
		return nil
	}

	// A json-rpc error is an explicit rejection by the node: the transaction is not in the network,
	// the system transaction is failed and the transfer can be failed safely.
	// Any other error (timeout, connection reset) is ambiguous: the records are kept,
	// the step is retried and the transaction is tracked by its hash.
	var rpcErr rpc.Error
	if !errors.As(sendErr, &rpcErr) {
		return fmt.Errorf("send transaction: %w", sendErr)
	}

	if err := pgx.BeginTxFunc(ctx, s.st.PSQLConn(), pgx.TxOptions{}, func(dbTx pgx.Tx) error {
		if err := s.st.TransferTransactions(repos.WithTx(dbTx)).Delete(ctx, systemTx.ID); err != nil {
			return fmt.Errorf("delete rejected system transaction: %w", err)
		}

		if isTransferTx {
			if err := s.bs.Transfers().ClearBroadcastAt(ctx, s.transfer.ID, repos.WithTx(dbTx)); err != nil {
				return fmt.Errorf("clear broadcast at: %w", err)
			}
		}

		return nil
	}); err != nil {
		return fmt.Errorf("send transaction: %w, rollback system transaction: %w", sendErr, err)
	}

	return fmt.Errorf("send transaction rejected by node: %w", sendErr)
}

// initPendingSystemTransaction create system transaction with pending status
func (s *FSM) initPendingSystemTransaction(ctx context.Context, hash string, dbTx pgx.Tx) (*models.TransferTransaction, error) {
	txType, err := s.prepareTransferTransactionTypeByStep()
	if err != nil {
		return nil, fmt.Errorf("prepare transfer transaction type: %w", err)
	}

	systemTx, err := s.st.TransferTransactions(repos.WithTx(dbTx)).Create(ctx, repo_transfer_transactions.CreateParams{
		TransferID: s.transfer.ID,
		TxHash:     hash,
		TxType:     *txType,
		Status:     models.TransferTransactionsStatusPending,
		Step:       s.wf.CurrentStep().Name,
	})
	if err != nil {
		return nil, fmt.Errorf("create transfer transaction: %w", err)
	}

	return systemTx, nil
}

// updateSystemTransactionStatus extracts and combines transaction expenses for ab EVM transactions.
// It updates (native_token_amount and native_token_fee) in the transfer_transactions table.
func (s *FSM) updateSystemTransactionStatus(ctx context.Context, tx *trxv2.Transaction, status models.TransferTransactionsStatus) error {
	// Validate input transaction
	if tx == nil {
		return fmt.Errorf("invalid transaction")
	}

	// Get transaction hash and workflow step
	txHash := tx.GetHash()
	if txHash == "" {
		return fmt.Errorf("invalid transaction: empty hash")
	}

	nativeTokenFee, err := decimal.NewFromString(tx.GetFee())
	if err != nil {
		return fmt.Errorf("failed to parse native token fee: %w", err)
	}

	nativeTokenAmount := decimal.Zero
	if tx.GetAssetIdentifier() == s.evm.Blockchain().GetAssetIdentifier() {
		nativeTokenAmount, err = decimal.NewFromString(tx.GetAmount())
		if err != nil {
			return fmt.Errorf("parse native token amount: %w", err)
		}
	}

	return s.st.TransferTransactions().UpdatePendingTxExpense(ctx, repo_transfer_transactions.UpdatePendingTxExpenseParams{
		NativeTokenAmount: nativeTokenAmount,
		NativeTokenFee:    nativeTokenFee,
		CurrentTxStatus:   status,
		TransferID:        s.transfer.ID,
		TxHash:            txHash,
	})
}

func (s *FSM) prepareTransferTransactionTypeByStep() (*models.TransferTransactionType, error) {
	switch s.wf.CurrentStep().Name {
	case stepSendBaseAssetForBurn:
		return utils.Pointer(models.TransferTransactionTypeSendBurnBaseAsset), nil
	case stepSending:
		return utils.Pointer(models.TransferTransactionTypeTransfer), nil
	default:
		return nil, fmt.Errorf("unknown transfer step: %s", s.wf.CurrentStep().Name)
	}
}
