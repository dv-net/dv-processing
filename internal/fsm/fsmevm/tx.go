package fsmevm

import (
	"fmt"
	"math/big"

	"github.com/dv-net/dv-processing/pkg/walletsdk/evm"
	"github.com/dv-net/dv-processing/pkg/walletsdk/evm/erc20"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
)

// nativeTransferGasLimit returns the gas limit of a native coin transfer: its estimate,
// but not less than the base cost of a transfer in the blockchain.
func nativeTransferGasLimit(blockchain wconstants.BlockchainType, estimate *evm.EstimateTransferResult) uint64 {
	return max(evm.GasLimitByBlockchain(blockchain), estimate.EstimateGasAmount.BigInt().Uint64())
}

// newNativeTransferTx builds an unsigned EIP-1559 transfer of the native coin.
func newNativeTransferTx(
	chainID *big.Int,
	nonce, gasLimit uint64,
	estimate *evm.EstimateTransferResult,
	to common.Address,
	amountWei *big.Int,
) *types.Transaction {
	return types.NewTx(&types.DynamicFeeTx{
		ChainID:   chainID,
		Nonce:     nonce,
		GasFeeCap: estimate.Estimate.MaxFeePerGas.BigInt(),
		GasTipCap: estimate.GasTipCap.BigInt(),
		Gas:       gasLimit,
		To:        &to,
		Value:     amountWei,
	})
}

// newERC20TransferTx builds an unsigned EIP-1559 call of ERC-20 transfer(to, amount).
// It is the transaction abigen's ERC20Transactor.Transfer builds with fees, gas and nonce set.
func newERC20TransferTx(
	chainID *big.Int,
	nonce, gasLimit uint64,
	estimate *evm.EstimateTransferResult,
	contract, to common.Address,
	amount *big.Int,
) (*types.Transaction, error) {
	erc20ABI, err := erc20.ERC20MetaData.GetAbi()
	if err != nil {
		return nil, fmt.Errorf("parse erc20 abi: %w", err)
	}

	data, err := erc20ABI.Pack("transfer", to, amount)
	if err != nil {
		return nil, fmt.Errorf("pack erc20 transfer: %w", err)
	}

	return types.NewTx(&types.DynamicFeeTx{
		ChainID:   chainID,
		Nonce:     nonce,
		GasFeeCap: estimate.Estimate.MaxFeePerGas.BigInt(),
		GasTipCap: estimate.GasTipCap.BigInt(),
		Gas:       gasLimit,
		To:        &contract,
		Value:     new(big.Int),
		Data:      data,
	}), nil
}
