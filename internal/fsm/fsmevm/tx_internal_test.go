package fsmevm

import (
	"crypto/ecdsa"
	"math/big"
	"testing"

	"github.com/dv-net/dv-processing/pkg/utils"
	"github.com/dv-net/dv-processing/pkg/walletsdk/evm"
	"github.com/dv-net/dv-processing/pkg/walletsdk/evm/erc20"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

const testMnemonic = "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about"

func testEstimate() *evm.EstimateTransferResult {
	return &evm.EstimateTransferResult{
		Estimate:          evm.EstimateFeeResult{MaxFeePerGas: decimal.NewFromInt(31_000_000_000)},
		EstimateGasAmount: decimal.NewFromInt(65_000),
		GasTipCap:         decimal.NewFromInt(1_500_000_000),
	}
}

// The unsigned transactions built for the signer, once signed, must be byte-for-byte
// the transactions processing signed before the signer existed.
func TestTxParityWithPreviousSigning(t *testing.T) {
	_, priv, _, err := evm.WalletPubKeyHash(testMnemonic, "", 7)
	require.NoError(t, err)

	estimate := testEstimate()
	to := common.HexToAddress("0x1111111111111111111111111111111111111111")
	contract := common.HexToAddress("0xdAC17F958D2ee523a2206206994597C13D831ec7")
	const nonce = uint64(42)

	for _, chainID := range []*big.Int{big.NewInt(1), big.NewInt(56), big.NewInt(42161)} {
		t.Run("native/"+chainID.String(), func(t *testing.T) {
			amountWei := big.NewInt(123_456_789_000)
			gasLimit := uint64(21_000)

			// previous: sendBaseAsset built and signed the tx in place
			prevTx := types.NewTx(&types.DynamicFeeTx{
				ChainID:   chainID,
				Nonce:     nonce,
				GasFeeCap: estimate.Estimate.MaxFeePerGas.BigInt(),
				GasTipCap: estimate.GasTipCap.BigInt(),
				Gas:       gasLimit,
				To:        utils.Pointer(to),
				Value:     amountWei,
				Data:      nil,
			})
			prev, err := types.SignTx(prevTx, types.LatestSignerForChainID(chainID), priv)
			require.NoError(t, err)

			unsigned := newNativeTransferTx(chainID, nonce, gasLimit, estimate, to, amountWei)
			got, err := types.SignTx(unsigned, types.LatestSignerForChainID(unsigned.ChainId()), priv)
			require.NoError(t, err)

			requireSameTx(t, prev, got)
		})

		t.Run("erc20/"+chainID.String(), func(t *testing.T) {
			amount := big.NewInt(1_000_000)
			gasLimit := estimate.EstimateGasAmount.BigInt().Uint64()

			// previous: abigen transactor with a keyed signer, fees, gas and nonce set, NoSend
			auth, err := bind.NewKeyedTransactorWithChainID(priv, chainID)
			require.NoError(t, err)
			auth.Value = big.NewInt(0)
			auth.Nonce = new(big.Int).SetUint64(nonce)
			auth.GasLimit = gasLimit
			auth.GasFeeCap = estimate.Estimate.MaxFeePerGas.BigInt()
			auth.GasTipCap = estimate.GasTipCap.BigInt()
			auth.NoSend = true

			transactor, err := erc20.NewERC20Transactor(contract, nil)
			require.NoError(t, err)
			prev, err := transactor.Transfer(auth, to, amount)
			require.NoError(t, err)

			unsigned, err := newERC20TransferTx(chainID, nonce, gasLimit, estimate, contract, to, amount)
			require.NoError(t, err)
			got, err := types.SignTx(unsigned, types.LatestSignerForChainID(unsigned.ChainId()), priv)
			require.NoError(t, err)

			requireSameTx(t, prev, got)
		})
	}
}

func requireSameTx(t *testing.T, want, got *types.Transaction) {
	t.Helper()

	wantBin, err := want.MarshalBinary()
	require.NoError(t, err)
	gotBin, err := got.MarshalBinary()
	require.NoError(t, err)

	require.Equal(t, wantBin, gotBin)
	require.Equal(t, want.Hash(), got.Hash())
}

// The unsigned transaction sent to dv-signer must carry the chain id: the signer
// checks it against the requested chain.
func TestUnsignedTxCarriesChainID(t *testing.T) {
	unsigned, err := newERC20TransferTx(big.NewInt(56), 1, 60_000, testEstimate(),
		common.HexToAddress("0x55d398326f99059fF775485246999027B3197955"),
		crypto.PubkeyToAddress(mustKey(t).PublicKey), big.NewInt(1))
	require.NoError(t, err)

	bin, err := unsigned.MarshalBinary()
	require.NoError(t, err)

	decoded := new(types.Transaction)
	require.NoError(t, decoded.UnmarshalBinary(bin))
	require.Equal(t, int64(56), decoded.ChainId().Int64())
	require.Equal(t, unsigned.Data(), decoded.Data())
}

func mustKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	return key
}

func TestNativeTransferGasLimit(t *testing.T) {
	tests := []struct {
		name       string
		blockchain wconstants.BlockchainType
		estimated  int64
		expected   uint64
	}{
		{"existing address", wconstants.BlockchainTypeEthereum, 21_000, 21_000},
		{"new address after Glamsterdam", wconstants.BlockchainTypeEthereum, 204_600, 204_600},
		{"never below the base limit", wconstants.BlockchainTypeArbitrum, 21_000, 38_000},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			estimate := testEstimate()
			estimate.EstimateGasAmount = decimal.NewFromInt(tt.estimated)
			require.Equal(t, tt.expected, nativeTransferGasLimit(tt.blockchain, estimate))
		})
	}
}
