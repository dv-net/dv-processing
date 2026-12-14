package reference

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"

	btctxscript "github.com/btcsuite/btcd/txscript"
	btcwire "github.com/btcsuite/btcd/wire"
	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/pkg/walletsdk/bch"
	"github.com/dv-net/dv-processing/pkg/walletsdk/btc"
	"github.com/dv-net/dv-processing/pkg/walletsdk/doge"
	"github.com/dv-net/dv-processing/pkg/walletsdk/ltc"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	bchtxscript "github.com/gcash/bchd/txscript"
	bchwire "github.com/gcash/bchd/wire"
	ltctxscript "github.com/ltcsuite/ltcd/txscript"
	ltcwire "github.com/ltcsuite/ltcd/wire"
)

// SignBitcoinLike implements signer.Signer.
func (s *Signer) SignBitcoinLike(ctx context.Context, req signer.BitcoinLikeRequest) ([]byte, error) {
	if s.sdk == nil {
		return nil, errors.New("sign bitcoin-like: wallet sdk is not set")
	}

	if len(req.Inputs) == 0 {
		return nil, errors.New("sign bitcoin-like: no inputs")
	}

	mnemonic, passphrase, err := s.ownerSeed(ctx, req.OwnerID)
	if err != nil {
		return nil, err
	}

	var signed []byte
	switch req.Blockchain {
	case wconstants.BlockchainTypeBitcoin:
		signed, err = s.signBTC(req, mnemonic, passphrase)
	case wconstants.BlockchainTypeLitecoin:
		signed, err = s.signLTC(req, mnemonic, passphrase)
	case wconstants.BlockchainTypeDogecoin:
		signed, err = s.signDOGE(req, mnemonic, passphrase)
	case wconstants.BlockchainTypeBitcoinCash:
		signed, err = s.signBCH(req, mnemonic, passphrase)
	default:
		return nil, fmt.Errorf("sign bitcoin-like: unsupported blockchain %s", req.Blockchain)
	}
	if err != nil {
		return nil, fmt.Errorf("sign %s: %w", req.Blockchain, err)
	}

	return signed, nil
}

// outPoint is a previous output spent by a transaction input.
type outPoint struct {
	hash  string
	index uint32
}

// prevOut is what walletsdk.TxInput needs besides the private key.
type prevOut struct {
	outPoint
	pkScript string
	amount   int64
}

// buildInputs derives the key of every input, checks that the key's script is the script
// of the spent output and makes the chain's TxInput with it. derive returns the key's
// script and a constructor of the input.
func buildInputs[I any](
	req signer.BitcoinLikeRequest,
	outPoints []outPoint,
	derive func(signer.BitcoinLikeInput) ([]byte, func(prevOut) I, error),
) ([]I, error) {
	if len(req.Inputs) != len(outPoints) {
		return nil, fmt.Errorf("%d inputs for %d transaction inputs", len(req.Inputs), len(outPoints))
	}

	inputs := make([]I, len(req.Inputs))
	for i, in := range req.Inputs {
		script, makeInput, err := derive(in)
		if err != nil {
			return nil, fmt.Errorf("input %d: derive key: %w", i, err)
		}

		if !bytes.Equal(script, in.PkScript) {
			return nil, fmt.Errorf("input %d: %w", i, signer.ErrSenderMismatch)
		}

		inputs[i] = makeInput(prevOut{
			outPoint: outPoints[i],
			pkScript: hex.EncodeToString(in.PkScript),
			amount:   in.Amount,
		})
	}

	return inputs, nil
}

// signAndSerialize signs the built transaction and serializes it.
func signAndSerialize(sign func() error, serialize func(io.Writer) error) ([]byte, error) {
	if err := sign(); err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	if err := serialize(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func btcOutPoints(tx *btcwire.MsgTx) []outPoint {
	res := make([]outPoint, len(tx.TxIn))
	for i, in := range tx.TxIn {
		res[i] = outPoint{hash: in.PreviousOutPoint.Hash.String(), index: in.PreviousOutPoint.Index}
	}
	return res
}

func ltcOutPoints(tx *ltcwire.MsgTx) []outPoint {
	res := make([]outPoint, len(tx.TxIn))
	for i, in := range tx.TxIn {
		res[i] = outPoint{hash: in.PreviousOutPoint.Hash.String(), index: in.PreviousOutPoint.Index}
	}
	return res
}

func bchOutPoints(tx *bchwire.MsgTx) []outPoint {
	res := make([]outPoint, len(tx.TxIn))
	for i, in := range tx.TxIn {
		res[i] = outPoint{hash: in.PreviousOutPoint.Hash.String(), index: in.PreviousOutPoint.Index}
	}
	return res
}

func (s *Signer) signBTC(req signer.BitcoinLikeRequest, mnemonic, passphrase string) ([]byte, error) { //nolint:dupl // the same flow over btcd, ltcd and bchd types
	tx := new(btcwire.MsgTx)
	if err := tx.Deserialize(bytes.NewReader(req.UnsignedTx)); err != nil {
		return nil, fmt.Errorf("decode transaction: %w", err)
	}

	inputs, err := buildInputs(req, btcOutPoints(tx), func(in signer.BitcoinLikeInput) ([]byte, func(prevOut) btc.TxInput, error) {
		data, err := s.sdk.BTC.GenerateAddress(btc.AddressType(in.Derivation.AddressType), mnemonic, passphrase, in.Derivation.Sequence)
		if err != nil {
			return nil, nil, err
		}
		script, err := btctxscript.PayToAddrScript(data.Address)
		return script, func(p prevOut) btc.TxInput {
			return btc.TxInput{PrivateKey: data.PrivateKey, PkScript: p.pkScript, Hash: p.hash, Sequence: p.index, Amount: p.amount}
		}, err
	})
	if err != nil {
		return nil, err
	}

	builder, err := btc.NewTxBuilderFromTx(s.sdk.BTC.ChainParams(), tx, inputs)
	if err != nil {
		return nil, err
	}
	return signAndSerialize(builder.SignTx, builder.MsgTx().Serialize)
}

func (s *Signer) signLTC(req signer.BitcoinLikeRequest, mnemonic, passphrase string) ([]byte, error) { //nolint:dupl // the same flow over btcd, ltcd and bchd types
	tx := new(ltcwire.MsgTx)
	if err := tx.Deserialize(bytes.NewReader(req.UnsignedTx)); err != nil {
		return nil, fmt.Errorf("decode transaction: %w", err)
	}

	inputs, err := buildInputs(req, ltcOutPoints(tx), func(in signer.BitcoinLikeInput) ([]byte, func(prevOut) ltc.TxInput, error) {
		data, err := s.sdk.LTC.GenerateAddress(ltc.AddressType(in.Derivation.AddressType), mnemonic, passphrase, in.Derivation.Sequence)
		if err != nil {
			return nil, nil, err
		}
		script, err := ltctxscript.PayToAddrScript(data.Address)
		return script, func(p prevOut) ltc.TxInput {
			return ltc.TxInput{PrivateKey: data.PrivateKey, PkScript: p.pkScript, Hash: p.hash, Sequence: p.index, Amount: p.amount}
		}, err
	})
	if err != nil {
		return nil, err
	}

	builder, err := ltc.NewTxBuilderFromTx(s.sdk.LTC.ChainParams(), tx, inputs)
	if err != nil {
		return nil, err
	}
	return signAndSerialize(builder.SignTx, builder.MsgTx().Serialize)
}

func (s *Signer) signDOGE(req signer.BitcoinLikeRequest, mnemonic, passphrase string) ([]byte, error) { //nolint:dupl // the same flow over btcd, ltcd and bchd types
	tx := new(ltcwire.MsgTx)
	if err := tx.Deserialize(bytes.NewReader(req.UnsignedTx)); err != nil {
		return nil, fmt.Errorf("decode transaction: %w", err)
	}

	// Dogecoin has only P2PKH addresses: the address type is not used
	inputs, err := buildInputs(req, ltcOutPoints(tx), func(in signer.BitcoinLikeInput) ([]byte, func(prevOut) doge.TxInput, error) {
		data, err := s.sdk.Doge.GenerateAddress(mnemonic, passphrase, in.Derivation.Sequence)
		if err != nil {
			return nil, nil, err
		}
		script, err := ltctxscript.PayToAddrScript(data.Address)
		return script, func(p prevOut) doge.TxInput {
			return doge.TxInput{PrivateKey: data.PrivateKey, PkScript: p.pkScript, Hash: p.hash, Sequence: p.index, Amount: p.amount}
		}, err
	})
	if err != nil {
		return nil, err
	}

	builder, err := doge.NewTxBuilderFromTx(s.sdk.Doge.ChainParams(), tx, inputs)
	if err != nil {
		return nil, err
	}
	return signAndSerialize(builder.SignTx, builder.MsgTx().Serialize)
}

func (s *Signer) signBCH(req signer.BitcoinLikeRequest, mnemonic, passphrase string) ([]byte, error) { //nolint:dupl // the same flow over btcd, ltcd and bchd types
	tx := new(bchwire.MsgTx)
	if err := tx.Deserialize(bytes.NewReader(req.UnsignedTx)); err != nil {
		return nil, fmt.Errorf("decode transaction: %w", err)
	}

	// Bitcoin Cash has only P2PKH addresses: the address type is not used
	inputs, err := buildInputs(req, bchOutPoints(tx), func(in signer.BitcoinLikeInput) ([]byte, func(prevOut) bch.TxInput, error) {
		data, err := s.sdk.BCH.GenerateAddress(mnemonic, passphrase, in.Derivation.Sequence)
		if err != nil {
			return nil, nil, err
		}
		script, err := bchtxscript.PayToAddrScript(data.Address)
		return script, func(p prevOut) bch.TxInput {
			return bch.TxInput{PrivateKey: data.PrivateKey, PkScript: p.pkScript, Hash: p.hash, Sequence: p.index, Amount: p.amount}
		}, err
	})
	if err != nil {
		return nil, err
	}

	builder, err := bch.NewTxBuilderFromTx(s.sdk.BCH.ChainParams(), tx, inputs)
	if err != nil {
		return nil, err
	}
	return signAndSerialize(builder.SignTx, builder.MsgTx().Serialize)
}
