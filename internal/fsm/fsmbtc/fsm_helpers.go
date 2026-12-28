package fsmbtc

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"

	"github.com/btcsuite/btcd/chaincfg/chainhash"

	"github.com/btcsuite/btcd/wire"
	"github.com/dv-net/dv-processing/internal/constants"
	"github.com/dv-net/dv-processing/internal/fsm/signctx"
	"github.com/dv-net/dv-processing/internal/services/webhooks"
	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/store/repos"
	"github.com/dv-net/dv-processing/internal/workflow"
	"github.com/dv-net/dv-processing/pkg/walletsdk/btc"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	"github.com/dv-net/dv-processing/rpccode"
	"github.com/shopspring/decimal"
)

type UTXO struct {
	TxHash   string
	Sequence int32
	// Amount in satoshis
	Amount   decimal.Decimal
	PkScript string
}

// getAddressUTXO
func (s *FSM) getAddressUTXO(ctx context.Context, fromAddress string) ([]UTXO, error) {
	utxosData, err := s.bs.EProxy().GetUTXO(ctx, wconstants.BlockchainTypeBitcoin, fromAddress)
	if err != nil {
		return nil, fmt.Errorf("get utxo: %w", err)
	}

	inputs := make(map[string]UTXO, 0)
	for _, item := range utxosData {
		utxoAmount, err := decimal.NewFromString(item.Amount)
		if err != nil {
			return nil, fmt.Errorf("convert amount %s: %w", item.Amount, err)
		}

		utxoAmount = utxoAmount.Mul(assetDecimals)

		if (s.minUTXOAmount.IsPositive() && utxoAmount.LessThan(s.minUTXOAmount)) || utxoAmount.IsZero() {
			continue
		}

		inputs[item.TxHash] = UTXO{
			TxHash:   item.TxHash,
			Sequence: item.Sequence,
			Amount:   utxoAmount,
			PkScript: item.PkScript,
		}
	}

	utxos := make([]UTXO, 0, len(inputs))
	for _, input := range inputs {
		utxos = append(utxos, input)
	}

	return utxos, nil
}

// getAddressesUTXO
func (s *FSM) processAddressesUTXOs(ctx context.Context, newTx *btc.TxBuilder, addresses []string) (decimal.Decimal, []signer.BitcoinLikeInput, error) {
	var totalUTXOAmount decimal.Decimal
	var signInputs []signer.BitcoinLikeInput

	// get UTXOs for all addresses
	for _, address := range addresses {
		// get utxo total amount and inputs
		utxos, err := s.getAddressUTXO(ctx, address)
		if err != nil {
			return totalUTXOAmount, nil, fmt.Errorf("prepare transfer: %w", err)
		}

		// get sequence for wallet
		sequence, err := s.bs.Wallets().GetSequenceByWalletType(ctx, s.transfer.WalletFromType, s.transfer.OwnerID, wconstants.BlockchainTypeBitcoin, address)
		if err != nil {
			return totalUTXOAmount, nil, fmt.Errorf("get sequence by wallet type: %w", err)
		}

		addrType, err := s.btc.WalletSDK.DecodeAddressType(address)
		if err != nil {
			return totalUTXOAmount, nil, fmt.Errorf("decode address type: %w", err)
		}

		for _, input := range utxos {
			pkScript, err := hex.DecodeString(input.PkScript)
			if err != nil {
				return totalUTXOAmount, nil, fmt.Errorf("decode pk script of %s: %w", input.TxHash, err)
			}

			txInput := btc.TxInput{
				PkScript: input.PkScript,
				Hash:     input.TxHash,
				Sequence: uint32(input.Sequence), //nolint:gosec
				Amount:   input.Amount.IntPart(),
			}

			if err := newTx.AddInput(txInput); err != nil {
				return totalUTXOAmount, nil, fmt.Errorf("add transaction input: hash %s, sequence %d: %w", input.TxHash, sequence, err)
			}

			signInputs = append(signInputs, signer.BitcoinLikeInput{
				Derivation: signer.Derivation{
					Blockchain:  wconstants.BlockchainTypeBitcoin,
					AddressType: string(addrType),
					Sequence:    uint32(sequence), //nolint:gosec
				},
				Amount:   input.Amount.IntPart(),
				PkScript: pkScript,
			})

			totalUTXOAmount = totalUTXOAmount.Add(input.Amount)
		}
	}

	return totalUTXOAmount, signInputs, nil
}

// signTx signs the built transaction through the signer. outputAddresses are the recipients
// of the outputs in their order. The result is checked to be the same transaction with
// only signatures added: the signer must not change what processing built.
func (s *FSM) signTx(ctx context.Context, newTx *btc.TxBuilder, inputs []signer.BitcoinLikeInput, outputAddresses []string) (*wire.MsgTx, error) {
	unsigned := newTx.MsgTx()
	if len(outputAddresses) < len(unsigned.TxOut) {
		return nil, fmt.Errorf("%d output addresses for %d outputs", len(outputAddresses), len(unsigned.TxOut))
	}

	sctx, err := signctx.Transfer(ctx, s.bs.Wallets(), s.transfer, wconstants.BlockchainTypeBitcoin)
	if err != nil {
		return nil, fmt.Errorf("transfer sign context: %w", err)
	}

	ownedOutputs := make([]*signer.Derivation, len(unsigned.TxOut))
	for i := range unsigned.TxOut {
		derivation, _, err := signctx.Owned(ctx, s.bs.Wallets(), s.transfer.OwnerID, wconstants.BlockchainTypeBitcoin, outputAddresses[i])
		if err != nil {
			return nil, fmt.Errorf("check output %d: %w", i, err)
		}

		if derivation != nil {
			addrType, err := s.btc.WalletSDK.DecodeAddressType(outputAddresses[i])
			if err != nil {
				return nil, fmt.Errorf("decode address type of output %d: %w", i, err)
			}
			derivation.AddressType = string(addrType)
		}

		ownedOutputs[i] = derivation
	}

	// the recipient is output 0: its derivation carries the address type
	if sctx.OwnedDestination != nil {
		sctx.OwnedDestination = ownedOutputs[0]
	}

	outputs := make([]signer.BitcoinLikeOutput, len(unsigned.TxOut))
	for i := range outputs {
		outputs[i] = signer.BitcoinLikeOutput{Address: outputAddresses[i], Owned: ownedOutputs[i]}
	}

	var buf bytes.Buffer
	if err := unsigned.Serialize(&buf); err != nil {
		return nil, fmt.Errorf("serialize transaction: %w", err)
	}

	signed, err := s.bs.Signer().SignBitcoinLike(ctx, signer.BitcoinLikeRequest{
		Context:     sctx,
		Blockchain:  wconstants.BlockchainTypeBitcoin,
		UnsignedTx:  buf.Bytes(),
		Inputs:      inputs,
		Outputs:     outputs,
		FetchPrevTx: s.fetchPrevTx,
	})
	if err != nil {
		return nil, fmt.Errorf("sign transaction: %w", err)
	}

	signedTx := new(wire.MsgTx)
	if err := signedTx.Deserialize(bytes.NewReader(signed)); err != nil {
		return nil, fmt.Errorf("decode signed transaction: %w", err)
	}

	if err := btc.SameUnsignedTx(unsigned, signedTx); err != nil {
		return nil, fmt.Errorf("sign transaction: %w", err)
	}

	return signedTx, nil
}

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
func (s *FSM) setTransferStatus(ctx context.Context, status constants.TransferStatus) error {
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

	if err := s.bs.Webhooks().BatchCreate(ctx, []webhooks.BatchCreateParams{params}); err != nil {
		return fmt.Errorf("create failed event: %w", err)
	}

	if err := s.bs.Transfers().SetStatus(ctx, s.transfer.ID, status); err != nil {
		return fmt.Errorf("set transfer status %s: %w", status, err)
	}

	return nil
}

// addOutputsAndFee adds the recipient output and, for a transfer with amount, the change output
// back to the sender address. The fee is subtracted from the change output, or from the recipient
// output for a whole amount transfer.
func (s *FSM) addOutputsAndFee(
	newTx *btc.TxBuilder,
	toAddress string,
	transferAmount, amountRemaining, feePerByte decimal.Decimal,
) (btc.CalculateTxSizeData, error) {
	var txSizeData btc.CalculateTxSizeData
	var err error

	if !s.transfer.WholeAmount && transferAmount.LessThan(dustThreshold) {
		return txSizeData, fmt.Errorf("transfer amount %s is less than dust threshold %s", transferAmount.String(), dustThreshold.String())
	}

	// set output
	if err := newTx.AddOutput(toAddress, transferAmount); err != nil {
		return txSizeData, fmt.Errorf("add transaction output for address %s: %w", toAddress, err)
	}

	// For a transfer with amount the remaining amount is sent back to the sender address
	// and the fee is paid from it, so the recipient receives exactly the requested amount.
	feeOutputIdx := 0
	if !s.transfer.WholeAmount {
		if err := newTx.AddOutput(s.transfer.FromAddresses[0], amountRemaining); err != nil {
			return txSizeData, fmt.Errorf("add change output for address %s: %w", s.transfer.FromAddresses[0], err)
		}

		feeOutputIdx = 1
	}

	// emulate transaction and calculate fee
	txSizeData, err = newTx.EstimateTxSize(feePerByte)
	if err != nil {
		return txSizeData, fmt.Errorf("emulate transaction size: %w", err)
	}

	// Refunds of the native coin pay the fee from the recipient output and return the change in full.
	// Change below the dust threshold is dropped and goes to the fee.
	if s.transfer.FeeFromAmount() {
		if amountRemaining.LessThan(dustThreshold) {
			newTx.MsgTx().TxOut = newTx.MsgTx().TxOut[:1]

			txSizeData, err = newTx.EstimateTxSize(feePerByte)
			if err != nil {
				return txSizeData, fmt.Errorf("emulate transaction size without change: %w", err)
			}
		}

		if transferAmount.Sub(txSizeData.TotalFee).LessThan(dustThreshold) {
			return txSizeData, fmt.Errorf(
				"%w: refund amount %s does not cover fee %s",
				rpccode.GetErrorByCode(rpccode.RPCCodeRefundInsufficientFee), transferAmount.String(), txSizeData.TotalFee.String(),
			)
		}

		newTx.MsgTx().TxOut[0].Value -= txSizeData.TotalFee.IntPart()

		return txSizeData, nil
	}

	// Change after the fee would be a dust output rejected by the network,
	// so drop it and leave the whole remaining amount as the fee.
	if !s.transfer.WholeAmount && amountRemaining.Sub(txSizeData.TotalFee).LessThan(dustThreshold) {
		newTx.MsgTx().TxOut = newTx.MsgTx().TxOut[:1]
		feeOutputIdx = -1

		txSizeData, err = newTx.EstimateTxSize(feePerByte)
		if err != nil {
			return txSizeData, fmt.Errorf("emulate transaction size without change: %w", err)
		}

		if amountRemaining.LessThan(txSizeData.TotalFee) {
			return txSizeData, fmt.Errorf(
				"insufficient funds for fee: remaining %s, fee %s",
				amountRemaining.String(), txSizeData.TotalFee.String(),
			)
		}

		txSizeData.TotalFee = amountRemaining
	}

	// set fee to the original transaction
	if feeOutputIdx >= 0 {
		newTx.MsgTx().TxOut[feeOutputIdx].Value -= txSizeData.TotalFee.IntPart()
	}

	return txSizeData, nil
}

// getFeePerByte returns the fee per byte for the transfer: from the request if it is set,
// otherwise the current network rate estimated by the node. If the node has no estimate yet,
// the configured fee per byte is used.
//
// The fee per byte must not exceed the max fee from the request or,
// for transfers from hot wallets, the configured fee per byte.
func (s *FSM) getFeePerByte(ctx context.Context) (decimal.Decimal, error) {
	var feePerByte decimal.Decimal
	switch {
	case s.transfer.Fee.Valid && s.transfer.Fee.Decimal.IsPositive():
		feePerByte = s.transfer.Fee.Decimal
	case s.config.Blockchain.Bitcoin.Network == "testnet":
		feePerByte = decimal.NewFromInt(5)
	default:
		estimated, err := s.btc.EstimateFeePerByte(ctx)
		if err != nil {
			return decimal.Zero, fmt.Errorf("estimate fee per byte: %w", err)
		}

		feePerByte = estimated
		if !feePerByte.IsPositive() {
			feePerByte = s.feePerByte
		}
	}

	if !feePerByte.IsPositive() {
		return decimal.Zero, fmt.Errorf("fee per byte is not estimated by the node and not set in the config")
	}

	// The node estimate can be below the node minimum relay fee, and the transaction would be rejected.
	minFeePerByte, err := s.btc.MinRelayFeePerByte(ctx)
	if err != nil {
		return decimal.Zero, fmt.Errorf("get min relay fee per byte: %w", err)
	}

	feePerByte = decimal.Max(feePerByte, minFeePerByte)

	var maxFeePerByte decimal.Decimal
	if s.transfer.FeeMax.Valid {
		maxFeePerByte = s.transfer.FeeMax.Decimal
	} else if s.transfer.WalletFromType == constants.WalletTypeHot {
		maxFeePerByte = s.feePerByte
	}

	if maxFeePerByte.IsPositive() && feePerByte.GreaterThan(maxFeePerByte) {
		return decimal.Zero, fmt.Errorf(
			"%w: fee per byte is exceeded: %s > %s",
			rpccode.GetErrorByCode(rpccode.RPCCodeMaxFeeExceeded), feePerByte.String(), maxFeePerByte.String(),
		)
	}

	return feePerByte, nil
}

// fetchPrevTx returns a previous transaction from the node: dv-signer needs it for P2PKH
// inputs. The node must keep a transaction index (txindex=1) to find confirmed transactions.
func (s *FSM) fetchPrevTx(ctx context.Context, txid string) ([]byte, error) {
	hash, err := chainhash.NewHashFromStr(txid)
	if err != nil {
		return nil, fmt.Errorf("parse txid %s: %w", txid, err)
	}

	raw, err := s.btc.Node().GetRawTransaction(ctx, hash.String())
	if err != nil {
		return nil, fmt.Errorf("get raw transaction %s (does the node keep txindex?): %w", txid, err)
	}

	var tx wire.MsgTx
	if err := tx.Deserialize(bytes.NewReader(raw)); err != nil {
		return nil, fmt.Errorf("parse transaction %s: %w", txid, err)
	}

	var buf bytes.Buffer
	if err := tx.Serialize(&buf); err != nil {
		return nil, fmt.Errorf("serialize transaction %s: %w", txid, err)
	}

	return buf.Bytes(), nil
}
