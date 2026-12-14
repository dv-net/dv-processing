package reference_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"testing"

	btctxscript "github.com/btcsuite/btcd/txscript"
	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/signer/reference"
	"github.com/dv-net/dv-processing/pkg/walletsdk"
	"github.com/dv-net/dv-processing/pkg/walletsdk/bch"
	"github.com/dv-net/dv-processing/pkg/walletsdk/btc"
	"github.com/dv-net/dv-processing/pkg/walletsdk/doge"
	"github.com/dv-net/dv-processing/pkg/walletsdk/ltc"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	bchtxscript "github.com/gcash/bchd/txscript"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	ltctxscript "github.com/ltcsuite/ltcd/txscript"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

const prevTxID = "0c1a00189296a937e9bbee4114eb4283edb700834624924e48ca44d04281d712"

// btcLikeCase builds the same transaction twice: signed by the walletsdk builder with
// private keys (the old path) and unsigned for the signer. sequences are the derivations
// of the inputs, in their order.
type btcLikeCase struct {
	name       string
	blockchain wconstants.BlockchainType
	addrType   string
	build      func(t *testing.T, sdk *walletsdk.SDK, sequences []uint32) (oldSigned, unsigned []byte, inputs []signer.BitcoinLikeInput, estimateVSize, signedVSize int64)
}

func TestSignBitcoinLike(t *testing.T) {
	ownerID := uuid.New()
	owners := fakeOwners{ownerID: {
		ID:         ownerID,
		Mnemonic:   testMnemonic,
		PassPhrase: pgtype.Text{String: "pass", Valid: true},
	}}
	sdk := walletsdk.New(walletsdk.Config{})
	s := reference.New(owners, false, sdk)

	cases := []btcLikeCase{
		{"btc p2pkh", wconstants.BlockchainTypeBitcoin, string(btc.AddressTypeP2PKH), buildBTC(btc.AddressTypeP2PKH)},
		{"btc p2wpkh", wconstants.BlockchainTypeBitcoin, string(btc.AddressTypeP2WPKH), buildBTC(btc.AddressTypeP2WPKH)},
		{"btc p2tr", wconstants.BlockchainTypeBitcoin, string(btc.AddressTypeP2TR), buildBTC(btc.AddressTypeP2TR)},
		{"ltc p2pkh", wconstants.BlockchainTypeLitecoin, string(ltc.AddressTypeP2PKH), buildLTC(ltc.AddressTypeP2PKH)},
		{"ltc p2wpkh", wconstants.BlockchainTypeLitecoin, string(ltc.AddressTypeP2WPKH), buildLTC(ltc.AddressTypeP2WPKH)},
		{"ltc p2tr", wconstants.BlockchainTypeLitecoin, string(ltc.AddressTypeP2TR), buildLTC(ltc.AddressTypeP2TR)},
		{"doge p2pkh", wconstants.BlockchainTypeDogecoin, "", buildDOGE},
		{"bch p2pkh", wconstants.BlockchainTypeBitcoinCash, "", buildBCH},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sequences := []uint32{3, 7, 3}
			oldSigned, unsigned, inputs, estimate, actual := tc.build(t, sdk, sequences)
			for i := range inputs {
				inputs[i].Derivation.AddressType = tc.addrType
			}

			req := signer.BitcoinLikeRequest{
				Context:    signer.Context{OwnerID: ownerID, RequestID: "t", Purpose: signer.PurposeWithdrawal},
				Blockchain: tc.blockchain,
				UnsignedTx: unsigned,
				Inputs:     inputs,
				Outputs:    []signer.BitcoinLikeOutput{{Address: "external"}},
			}

			signed, err := s.SignBitcoinLike(context.Background(), req)
			require.NoError(t, err)
			require.Equal(t, hex.EncodeToString(oldSigned), hex.EncodeToString(signed), "the signer must sign exactly as the old path")

			require.GreaterOrEqual(t, estimate, actual, "the estimate must not be below the signed size")
			require.LessOrEqual(t, estimate-actual, int64(len(inputs)), "the estimate is at most a byte per input above")

			t.Run("refuses a key of another sequence", func(t *testing.T) {
				r := req
				r.Inputs = append([]signer.BitcoinLikeInput(nil), inputs...)
				r.Inputs[1].Derivation.Sequence = 8
				_, err := s.SignBitcoinLike(context.Background(), r)
				require.ErrorIs(t, err, signer.ErrSenderMismatch)
			})

			t.Run("refuses a wrong number of inputs", func(t *testing.T) {
				r := req
				r.Inputs = inputs[:2]
				_, err := s.SignBitcoinLike(context.Background(), r)
				require.Error(t, err)
			})
		})
	}
}

func buildBTC(addrType btc.AddressType) func(*testing.T, *walletsdk.SDK, []uint32) ([]byte, []byte, []signer.BitcoinLikeInput, int64, int64) {
	return func(t *testing.T, sdk *walletsdk.SDK, sequences []uint32) ([]byte, []byte, []signer.BitcoinLikeInput, int64, int64) {
		t.Helper()
		oldTx := btc.NewTxBuilder(sdk.BTC.ChainParams())
		newTx := btc.NewTxBuilder(sdk.BTC.ChainParams())
		var inputs []signer.BitcoinLikeInput
		for i, seq := range sequences {
			data, err := sdk.BTC.GenerateAddress(addrType, testMnemonic, "pass", seq)
			require.NoError(t, err)
			script, err := btctxscript.PayToAddrScript(data.Address)
			require.NoError(t, err)

			in := btc.TxInput{PkScript: hex.EncodeToString(script), Hash: prevTxID, Sequence: uint32(i), Amount: 100_000} //nolint:gosec
			require.NoError(t, newTx.AddInput(in))
			in.PrivateKey = data.PrivateKey
			require.NoError(t, oldTx.AddInput(in))
			inputs = append(inputs, signer.BitcoinLikeInput{
				Derivation: signer.Derivation{Blockchain: wconstants.BlockchainTypeBitcoin, Sequence: seq},
				Amount:     100_000,
				PkScript:   script,
			})
		}
		to, err := sdk.BTC.GenerateAddress(btc.AddressTypeP2WPKH, testMnemonic, "other", 0)
		require.NoError(t, err)
		require.NoError(t, oldTx.AddOutput(to.Address.String(), decimal.NewFromInt(250_000)))
		require.NoError(t, newTx.AddOutput(to.Address.String(), decimal.NewFromInt(250_000)))

		estimate, err := newTx.EstimateTxSize(decimal.NewFromInt(1))
		require.NoError(t, err)
		require.NoError(t, oldTx.SignTx())
		actual := oldTx.CalculateTxSize(decimal.NewFromInt(1))

		var oldBuf, newBuf bytes.Buffer
		require.NoError(t, oldTx.MsgTx().Serialize(&oldBuf))
		require.NoError(t, newTx.MsgTx().Serialize(&newBuf))
		return oldBuf.Bytes(), newBuf.Bytes(), inputs, estimate.VSize.IntPart(), actual.VSize.IntPart()
	}
}

func buildLTC(addrType ltc.AddressType) func(*testing.T, *walletsdk.SDK, []uint32) ([]byte, []byte, []signer.BitcoinLikeInput, int64, int64) {
	return func(t *testing.T, sdk *walletsdk.SDK, sequences []uint32) ([]byte, []byte, []signer.BitcoinLikeInput, int64, int64) {
		t.Helper()
		oldTx := ltc.NewTxBuilder(sdk.LTC.ChainParams())
		newTx := ltc.NewTxBuilder(sdk.LTC.ChainParams())
		var inputs []signer.BitcoinLikeInput
		for i, seq := range sequences {
			data, err := sdk.LTC.GenerateAddress(addrType, testMnemonic, "pass", seq)
			require.NoError(t, err)
			script, err := ltctxscript.PayToAddrScript(data.Address)
			require.NoError(t, err)

			in := ltc.TxInput{PkScript: hex.EncodeToString(script), Hash: prevTxID, Sequence: uint32(i), Amount: 100_000} //nolint:gosec
			require.NoError(t, newTx.AddInput(in))
			in.PrivateKey = data.PrivateKey
			require.NoError(t, oldTx.AddInput(in))
			inputs = append(inputs, signer.BitcoinLikeInput{
				Derivation: signer.Derivation{Blockchain: wconstants.BlockchainTypeLitecoin, Sequence: seq},
				Amount:     100_000,
				PkScript:   script,
			})
		}
		to, err := sdk.LTC.GenerateAddress(ltc.AddressTypeP2WPKH, testMnemonic, "other", 0)
		require.NoError(t, err)
		require.NoError(t, oldTx.AddOutput(to.Address.String(), decimal.NewFromInt(250_000)))
		require.NoError(t, newTx.AddOutput(to.Address.String(), decimal.NewFromInt(250_000)))

		estimate, err := newTx.EstimateTxSize(decimal.NewFromInt(1))
		require.NoError(t, err)
		require.NoError(t, oldTx.SignTx())
		actual := oldTx.CalculateTxSize(decimal.NewFromInt(1))

		var oldBuf, newBuf bytes.Buffer
		require.NoError(t, oldTx.MsgTx().Serialize(&oldBuf))
		require.NoError(t, newTx.MsgTx().Serialize(&newBuf))
		return oldBuf.Bytes(), newBuf.Bytes(), inputs, estimate.VSize.IntPart(), actual.VSize.IntPart()
	}
}

func buildDOGE(t *testing.T, sdk *walletsdk.SDK, sequences []uint32) ([]byte, []byte, []signer.BitcoinLikeInput, int64, int64) {
	t.Helper()
	oldTx := doge.NewTxBuilder(sdk.Doge.ChainParams())
	newTx := doge.NewTxBuilder(sdk.Doge.ChainParams())
	var inputs []signer.BitcoinLikeInput
	for i, seq := range sequences {
		data, err := sdk.Doge.GenerateAddress(testMnemonic, "pass", seq)
		require.NoError(t, err)
		script, err := ltctxscript.PayToAddrScript(data.Address)
		require.NoError(t, err)

		in := doge.TxInput{PkScript: hex.EncodeToString(script), Hash: prevTxID, Sequence: uint32(i), Amount: 100_000_000} //nolint:gosec
		require.NoError(t, newTx.AddInput(in))
		in.PrivateKey = data.PrivateKey
		require.NoError(t, oldTx.AddInput(in))
		inputs = append(inputs, signer.BitcoinLikeInput{
			Derivation: signer.Derivation{Blockchain: wconstants.BlockchainTypeDogecoin, Sequence: seq},
			Amount:     100_000_000,
			PkScript:   script,
		})
	}
	to, err := sdk.Doge.GenerateAddress(testMnemonic, "other", 0)
	require.NoError(t, err)
	require.NoError(t, oldTx.AddOutput(to.Address.String(), decimal.NewFromInt(250_000_000)))
	require.NoError(t, newTx.AddOutput(to.Address.String(), decimal.NewFromInt(250_000_000)))

	estimate, err := newTx.EstimateTxSize(decimal.NewFromInt(1))
	require.NoError(t, err)
	require.NoError(t, oldTx.SignTx())
	actual := oldTx.CalculateTxSize(decimal.NewFromInt(1))

	var oldBuf, newBuf bytes.Buffer
	require.NoError(t, oldTx.MsgTx().Serialize(&oldBuf))
	require.NoError(t, newTx.MsgTx().Serialize(&newBuf))
	return oldBuf.Bytes(), newBuf.Bytes(), inputs, estimate.VSize.IntPart(), actual.VSize.IntPart()
}

func buildBCH(t *testing.T, sdk *walletsdk.SDK, sequences []uint32) ([]byte, []byte, []signer.BitcoinLikeInput, int64, int64) {
	t.Helper()
	oldTx := bch.NewTxBuilder(sdk.BCH.ChainParams())
	newTx := bch.NewTxBuilder(sdk.BCH.ChainParams())
	var inputs []signer.BitcoinLikeInput
	for i, seq := range sequences {
		data, err := sdk.BCH.GenerateAddress(testMnemonic, "pass", seq)
		require.NoError(t, err)
		script, err := bchtxscript.PayToAddrScript(data.Address)
		require.NoError(t, err)

		in := bch.TxInput{PkScript: hex.EncodeToString(script), Hash: prevTxID, Sequence: uint32(i), Amount: 100_000} //nolint:gosec
		require.NoError(t, newTx.AddInput(in))
		in.PrivateKey = data.PrivateKey
		require.NoError(t, oldTx.AddInput(in))
		inputs = append(inputs, signer.BitcoinLikeInput{
			Derivation: signer.Derivation{Blockchain: wconstants.BlockchainTypeBitcoinCash, Sequence: seq},
			Amount:     100_000,
			PkScript:   script,
		})
	}
	to, err := sdk.BCH.GenerateAddress(testMnemonic, "other", 0)
	require.NoError(t, err)
	require.NoError(t, oldTx.AddOutput(to.Address.String(), decimal.NewFromInt(250_000)))
	require.NoError(t, newTx.AddOutput(to.Address.String(), decimal.NewFromInt(250_000)))

	estimate, err := newTx.EstimateTxSize(decimal.NewFromInt(1))
	require.NoError(t, err)
	require.NoError(t, oldTx.SignTx())
	actual := oldTx.CalculateTxSize(decimal.NewFromInt(1))

	var oldBuf, newBuf bytes.Buffer
	require.NoError(t, oldTx.MsgTx().Serialize(&oldBuf))
	require.NoError(t, newTx.MsgTx().Serialize(&newBuf))
	return oldBuf.Bytes(), newBuf.Bytes(), inputs, estimate.VSize.IntPart(), actual.VSize.IntPart()
}
