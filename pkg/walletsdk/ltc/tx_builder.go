package ltc

import (
	"bytes"
	"encoding/hex"
	"fmt"

	"github.com/ltcsuite/ltcd/btcec/v2"
	"github.com/ltcsuite/ltcd/chaincfg"
	"github.com/ltcsuite/ltcd/chaincfg/chainhash"
	"github.com/ltcsuite/ltcd/ltcutil"
	"github.com/ltcsuite/ltcd/txscript"
	"github.com/ltcsuite/ltcd/wire"
	"github.com/shopspring/decimal"
)

type TxInput struct {
	PrivateKey *btcec.PrivateKey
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

	txIn := wire.NewTxIn(outPoint, nil, nil)

	// Add RBF flag
	// More details: https://learnmeabitcoin.com/technical/transaction/input/sequence/#replace-by-fee-usage
	txIn.Sequence = 0xfffffffd
	s.tx.AddTxIn(txIn)
	s.Inputs = append(s.Inputs, input)

	return nil
}

func (s *TxBuilder) AddOutput(address string, amount decimal.Decimal) error {
	for _, out := range s.outputs {
		if out.address == address {
			return ErrOutputAlreadyExists
		}
	}

	addr, err := ltcutil.DecodeAddress(address, s.chainParams)
	if err != nil {
		return fmt.Errorf("decode address %s", address)
	}

	pk, err := txscript.PayToAddrScript(addr)
	if err != nil {
		return fmt.Errorf("PayToAddrScript error: %w", err)
	}

	s.tx.AddTxOut(wire.NewTxOut(amount.IntPart(), pk))
	s.outputs = append(s.outputs, txOutput{address: address, amount: amount})

	return nil
}

// SignTx
func (s *TxBuilder) SignTx() error {
	if len(s.Inputs) == 0 {
		return fmt.Errorf("no inputs to sign")
	}

	multiFetcher := txscript.NewMultiPrevOutFetcher(nil)
	for i, input := range s.Inputs {
		scriptBytes, err := hex.DecodeString(input.PkScript)
		if err != nil {
			return fmt.Errorf("cannot decode pkScript for input %d: %w", i, err)
		}
		txHash, err := chainhash.NewHashFromStr(input.Hash)
		if err != nil {
			return err
		}

		outPoint := wire.NewOutPoint(txHash, input.Sequence)
		txOut := wire.NewTxOut(input.Amount, scriptBytes)

		multiFetcher.AddPrevOut(*outPoint, txOut)
	}

	// Calculate the signature hash for each input and sign it
	txSigHashes := txscript.NewTxSigHashes(s.tx, multiFetcher)

	for idx, input := range s.Inputs {
		if err := s.signTxIn(idx, input, txSigHashes, multiFetcher); err != nil {
			return fmt.Errorf("cannot sign input: %w", err)
		}
	}
	return nil
}

func (s *TxBuilder) signTxIn(index int, input TxInput, txSigHashes *txscript.TxSigHashes, outFetcher txscript.PrevOutputFetcher) error {
	scriptBytes, err := hex.DecodeString(input.PkScript)
	if err != nil {
		return fmt.Errorf("cannot decode source pk script: %w", err)
	}

	// P2PKH
	if txscript.IsPayToPubKeyHash(scriptBytes) {
		sig, err := txscript.SignatureScript(s.tx, index, scriptBytes, txscript.SigHashAll, input.PrivateKey, true)
		if err != nil {
			return fmt.Errorf("cannot create signature for P2PKH: %w", err)
		}
		s.tx.TxIn[index].SignatureScript = sig
	}

	// P2SH
	if txscript.IsPayToScriptHash(scriptBytes) {
		redeemScript, err := txscript.NewScriptBuilder().
			AddOp(txscript.OP_0).
			AddData(input.PrivateKey.PubKey().SerializeUncompressed()).
			Script()
		if err != nil {
			return fmt.Errorf("cannot create redeem script: %w", err)
		}

		sig, err := txscript.RawTxInSignature(s.tx, index, redeemScript, txscript.SigHashAll, input.PrivateKey)
		if err != nil {
			return fmt.Errorf("cannot create signature for P2SH: %w", err)
		}

		s.tx.TxIn[index].SignatureScript, err = txscript.NewScriptBuilder().
			AddOp(txscript.OP_0).
			AddData(sig).
			AddData(redeemScript).Script()
		if err != nil {
			return fmt.Errorf("cannot create signature script for P2SH: %w", err)
		}
	}

	// P2WPKH
	if txscript.IsPayToWitnessPubKeyHash(scriptBytes) {
		witness, err := txscript.WitnessSignature(s.tx, txSigHashes, index, input.Amount, scriptBytes, txscript.SigHashAll, input.PrivateKey, true)
		if err != nil {
			return fmt.Errorf("cannot create witness signature for P2WPKH: %w", err)
		}
		s.tx.TxIn[index].Witness = witness
	}

	// P2TR
	if txscript.IsPayToTaproot(scriptBytes) {
		s.tx.TxIn[index].Witness, err = txscript.TaprootWitnessSignature(s.tx, txSigHashes, index, input.Amount, scriptBytes, txscript.SigHashDefault, input.PrivateKey)
		if err != nil {
			return fmt.Errorf("cannot create Taproot witness signature: %w", err)
		}
	}

	flags := txscript.StandardVerifyFlags
	vm, err := txscript.NewEngine(scriptBytes, s.tx, index, flags, nil, txSigHashes, input.Amount, outFetcher)
	if err != nil {
		return fmt.Errorf("cannot create script engine: %w", err)
	}

	if err := vm.Execute(); err != nil {
		return fmt.Errorf("cannot execute vm script: %w", err)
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
	txStrippedSize := decimal.NewFromInt(int64(s.tx.SerializeSizeStripped()))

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

// maxECDSASigLen is the longest DER ECDSA signature with a low S (71 bytes) and the sighash byte.
const maxECDSASigLen = 72

// compressedPubKeyLen is the length of a compressed public key.
const compressedPubKeyLen = 33

// EstimateTxSize calculates the size of the transaction and the fee for it as if every input
// were signed with the longest possible signature. The transaction is not signed: keys stay
// in the signer, and the fee is never below the fee of the signed transaction.
func (s *TxBuilder) EstimateTxSize(feePerByte decimal.Decimal) (CalculateTxSizeData, error) {
	tx := s.tx.Copy()
	for i, input := range s.Inputs {
		pkScript, err := hex.DecodeString(input.PkScript)
		if err != nil {
			return CalculateTxSizeData{}, fmt.Errorf("decode pk script of input %d: %w", i, err)
		}

		if err := fillDummySignature(tx.TxIn[i], pkScript); err != nil {
			return CalculateTxSizeData{}, fmt.Errorf("input %d: %w", i, err)
		}
	}

	return (&TxBuilder{tx: tx, chainParams: s.chainParams}).CalculateTxSize(feePerByte), nil
}

// fillDummySignature fills the input with a signature script and witness of the longest
// possible size for the script type.
func fillDummySignature(in *wire.TxIn, pkScript []byte) error {
	sig := make([]byte, maxECDSASigLen)
	pubKey := make([]byte, compressedPubKeyLen)

	switch {
	case txscript.IsPayToPubKeyHash(pkScript):
		script, err := txscript.NewScriptBuilder().AddData(sig).AddData(pubKey).Script()
		if err != nil {
			return err
		}
		in.SignatureScript = script
	case txscript.IsPayToScriptHash(pkScript):
		// P2SH-P2WPKH (BIP49): the redeem script is the 22-byte witness program
		script, err := txscript.NewScriptBuilder().AddData(make([]byte, 22)).Script()
		if err != nil {
			return err
		}
		in.SignatureScript = script
		in.Witness = wire.TxWitness{sig, pubKey}
	case txscript.IsPayToWitnessPubKeyHash(pkScript):
		in.Witness = wire.TxWitness{sig, pubKey}
	case txscript.IsPayToTaproot(pkScript):
		// key path spend with SigHashDefault: a 64-byte Schnorr signature
		in.Witness = wire.TxWitness{make([]byte, 64)}
	default:
		return fmt.Errorf("unsupported pk script %x", pkScript)
	}

	return nil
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
