package bch

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/gcash/bchd/bchec"
	"github.com/gcash/bchd/chaincfg"
	"github.com/gcash/bchd/chaincfg/chainhash"
	"github.com/gcash/bchd/txscript"
	"github.com/gcash/bchd/wire"
	"github.com/gcash/bchutil"
	"github.com/shopspring/decimal"
)

type TxInput struct {
	PrivateKey *bchec.PrivateKey
	PkScript   string
	Hash       string
	Sequence   uint32
	Amount     int64
}

type txOutput struct {
	address string
	amount  decimal.Decimal
}

type TxBuilder struct {
	tx          *wire.MsgTx
	chainParams *chaincfg.Params
	Inputs      []TxInput
	outputs     []txOutput
}

func NewTxBuilder(chainParams *chaincfg.Params) *TxBuilder {
	return &TxBuilder{
		tx:          wire.NewMsgTx(wire.TxVersion),
		chainParams: chainParams,
	}
}

// MsgTx
func (s *TxBuilder) MsgTx() *wire.MsgTx {
	return s.tx
}

func (s *TxBuilder) AddInput(input TxInput) error {
	s.Inputs = append(s.Inputs, input)

	h, err := chainhash.NewHashFromStr(input.Hash)
	if err != nil {
		return fmt.Errorf("cannot make hash from source tx: %w", err)
	}

	outPoint := wire.NewOutPoint(h, input.Sequence)
	for _, in := range s.tx.TxIn {
		if in.PreviousOutPoint.String() == outPoint.String() {
			return ErrInputAlreadyUsed
		}
	}

	txIn := wire.NewTxIn(outPoint, nil)

	// Add RBF flag
	// More details: https://learnmeabitcoin.com/technical/transaction/input/sequence/#replace-by-fee-usage
	txIn.Sequence = 0xfffffffd
	s.tx.AddTxIn(txIn)

	return nil
}

func (s *TxBuilder) AddOutput(address string, amount decimal.Decimal) error {
	for _, out := range s.outputs {
		if out.address == address {
			return ErrOutputAlreadyExists
		}
	}

	address = strings.TrimPrefix(address, s.chainParams.CashAddressPrefix+":")

	addr, err := bchutil.DecodeAddress(address, s.chainParams)
	if err != nil {
		return fmt.Errorf("decode address %s", address)
	}

	if address != addr.String() {
		return fmt.Errorf("addresses is not equal: %s != %s", address, addr.String())
	}

	pk, err := txscript.PayToAddrScript(addr)
	if err != nil {
		return fmt.Errorf("PayToAddrScript error: %w", err)
	}

	s.tx.AddTxOut(wire.NewTxOut(amount.IntPart(), pk, wire.TokenData{}))
	s.outputs = append(s.outputs, txOutput{address: address, amount: amount})

	return nil
}

// SignTx
func (s *TxBuilder) SignTx() error {
	if len(s.Inputs) == 0 {
		return fmt.Errorf("no inputs to sign")
	}

	for idx, input := range s.Inputs {
		if err := s.signTxIn(idx, input.PrivateKey, input.PkScript, input.Amount); err != nil {
			return fmt.Errorf("cannot sign input: %w", err)
		}
	}
	return nil
}

func (s *TxBuilder) signTxIn(index int, privateKey *bchec.PrivateKey, sourcePkScript string, amount int64) error {
	// Decoding the HEX-string of the original script
	srcScript, err := hex.DecodeString(sourcePkScript)
	if err != nil {
		return fmt.Errorf("invalid sourcePkScript: %w", err)
	}

	// We determine the closure to obtain a private key.
	getKey := txscript.KeyClosure(func(_ bchutil.Address) (*bchec.PrivateKey, bool, error) {
		return privateKey, true, nil
	})

	// We determine the short circuit to obtain the script.
	getScript := txscript.ScriptClosure(func(_ bchutil.Address) ([]byte, error) {
		return srcScript, nil
	})

	// We sign the input of the transaction using Sighashall.
	sigScript, err := txscript.SignTxOutput(s.chainParams, s.tx, index, amount,
		srcScript, txscript.SigHashAll, getKey, getScript, s.tx.TxIn[index].SignatureScript)
	if err != nil {
		return fmt.Errorf("failed to sign input: %w", err)
	}

	// Install the generated signature script.
	s.tx.TxIn[index].SignatureScript = sigScript

	// We check that the signature is correct.
	vm, err := txscript.NewEngine(srcScript, s.tx, index, txscript.StandardVerifyFlags, nil, nil, nil, amount)
	if err != nil {
		return fmt.Errorf("failed to create script engine: %w", err)
	}

	if err = vm.Execute(); err != nil {
		return fmt.Errorf("failed to execute script: %w", err)
	}

	return nil
}

type CalculateTxSizeData struct {
	TxFullSize     decimal.Decimal
	TxStrippedSize decimal.Decimal
	Weight         decimal.Decimal
	VSize          decimal.Decimal
	TotalFee       decimal.Decimal
}

// CalculateTxSize calculates the size of the transaction and the fee for it.
//
// Docs: https://github.com/bitcoin/bips/blob/master/bip-0141.mediawiki#transaction-size-calculations
func (s *TxBuilder) CalculateTxSize(feePerByte decimal.Decimal) CalculateTxSizeData {
	txFullSize := decimal.NewFromInt(int64(s.tx.SerializeSize()))
	txStrippedSize := decimal.NewFromInt(int64(s.tx.SerializeSize()))

	weight := txStrippedSize.Mul(decimal.NewFromInt(3)).Add(txFullSize)
	// the node rounds the virtual size up
	vSize := weight.Div(decimal.NewFromInt(4)).Ceil()

	// A signature can get one byte longer when the transaction is signed again with the final fee,
	// so one extra byte per input is paid for to stay above the node minimum relay fee.
	feeSize := vSize.Add(decimal.NewFromInt(int64(len(s.tx.TxIn))))
	totalFee := feeSize.Mul(feePerByte).Ceil()

	res := CalculateTxSizeData{
		TxFullSize:     txFullSize,
		TxStrippedSize: txStrippedSize,
		Weight:         weight,
		VSize:          vSize,
		TotalFee:       totalFee,
	}

	return res
}

// schnorrSigLen is the length of a BCH Schnorr signature with the sighash byte:
// SignatureScript signs P2PKH inputs with Schnorr.
const schnorrSigLen = 65

// compressedPubKeyLen is the length of a compressed public key.
const compressedPubKeyLen = 33

// EstimateTxSize calculates the size of the transaction and the fee for it as if every input
// were signed. The transaction is not signed: keys stay in the signer.
func (s *TxBuilder) EstimateTxSize(feePerByte decimal.Decimal) (CalculateTxSizeData, error) {
	tx := s.tx.Copy()
	for i, input := range s.Inputs {
		pkScript, err := hex.DecodeString(input.PkScript)
		if err != nil {
			return CalculateTxSizeData{}, fmt.Errorf("decode pk script of input %d: %w", i, err)
		}

		if txscript.GetScriptClass(pkScript) != txscript.PubKeyHashTy {
			return CalculateTxSizeData{}, fmt.Errorf("input %d: unsupported pk script %x", i, pkScript)
		}

		script, err := txscript.NewScriptBuilder().
			AddData(make([]byte, schnorrSigLen)).
			AddData(make([]byte, compressedPubKeyLen)).
			Script()
		if err != nil {
			return CalculateTxSizeData{}, err
		}
		tx.TxIn[i].SignatureScript = script
	}

	return (&TxBuilder{tx: tx, chainParams: s.chainParams}).CalculateTxSize(feePerByte), nil
}

// NewTxBuilderFromTx wraps a transaction built by another TxBuilder (and serialized),
// with the inputs in the order of tx.TxIn. It is used by the signer to sign the transaction.
func NewTxBuilderFromTx(chainParams *chaincfg.Params, tx *wire.MsgTx, inputs []TxInput) (*TxBuilder, error) {
	if len(inputs) != len(tx.TxIn) {
		return nil, fmt.Errorf("%d inputs for %d transaction inputs", len(inputs), len(tx.TxIn))
	}

	for i, input := range inputs {
		h, err := chainhash.NewHashFromStr(input.Hash)
		if err != nil {
			return nil, fmt.Errorf("input %d: %w", i, err)
		}

		if tx.TxIn[i].PreviousOutPoint != *wire.NewOutPoint(h, input.Sequence) {
			return nil, fmt.Errorf("input %d does not match the transaction input %s", i, tx.TxIn[i].PreviousOutPoint)
		}
	}

	return &TxBuilder{tx: tx, chainParams: chainParams, Inputs: inputs}, nil
}

// SameUnsignedTx checks that signed is unsigned with only signature scripts and witnesses added.
func SameUnsignedTx(unsigned, signed *wire.MsgTx) error {
	if signed.Version != unsigned.Version || signed.LockTime != unsigned.LockTime {
		return fmt.Errorf("version or lock time changed")
	}

	if len(signed.TxIn) != len(unsigned.TxIn) || len(signed.TxOut) != len(unsigned.TxOut) {
		return fmt.Errorf("inputs or outputs changed")
	}

	for i := range unsigned.TxIn {
		if signed.TxIn[i].PreviousOutPoint != unsigned.TxIn[i].PreviousOutPoint ||
			signed.TxIn[i].Sequence != unsigned.TxIn[i].Sequence {
			return fmt.Errorf("input %d changed", i)
		}
	}

	for i := range unsigned.TxOut {
		if signed.TxOut[i].Value != unsigned.TxOut[i].Value ||
			!bytes.Equal(signed.TxOut[i].PkScript, unsigned.TxOut[i].PkScript) {
			return fmt.Errorf("output %d changed", i)
		}
	}

	return nil
}
