package transfers

import (
	"context"
	"fmt"
	"time"

	"github.com/dv-net/dv-processing/internal/constants"
	"github.com/dv-net/dv-processing/pkg/utils"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	"github.com/dv-net/dv-processing/rpccode"
	"github.com/shopspring/decimal"
	"golang.org/x/sync/errgroup"
)

// btcLikeFeeTimeout limits the fee estimate while the client waits for the transfer to be created
var btcLikeFeeTimeout = 10 * time.Second // changed in tests

func isBTCLike(blockchain wconstants.BlockchainType) bool {
	switch blockchain {
	case wconstants.BlockchainTypeBitcoin,
		wconstants.BlockchainTypeLitecoin,
		wconstants.BlockchainTypeBitcoinCash,
		wconstants.BlockchainTypeDogecoin:
		return true
	default:
		return false
	}
}

type btcLikeFeeSettings struct {
	estimator  btcLikeFeeEstimator
	feePerByte decimal.Decimal
	network    string
}

// btcLikeFeeSettings returns an error if the blockchain is disabled
func (s *Service) btcLikeFeeSettings(blockchain wconstants.BlockchainType) (btcLikeFeeSettings, error) {
	conf := s.config.Blockchain
	switch blockchain {
	case wconstants.BlockchainTypeBitcoin:
		if !conf.Bitcoin.Enabled {
			return btcLikeFeeSettings{}, rpccode.GetErrorByCode(rpccode.RPCCodeBlockchainIsDisabled)
		}
		return btcLikeFeeSettings{s.blockchains.Bitcoin, decimal.NewFromInt(conf.Bitcoin.Attributes.FeePerByte), conf.Bitcoin.Network}, nil
	case wconstants.BlockchainTypeLitecoin:
		if !conf.Litecoin.Enabled {
			return btcLikeFeeSettings{}, rpccode.GetErrorByCode(rpccode.RPCCodeBlockchainIsDisabled)
		}
		return btcLikeFeeSettings{s.blockchains.Litecoin, decimal.NewFromInt(conf.Litecoin.Attributes.FeePerByte), conf.Litecoin.Network}, nil
	case wconstants.BlockchainTypeBitcoinCash:
		if !conf.BitcoinCash.Enabled {
			return btcLikeFeeSettings{}, rpccode.GetErrorByCode(rpccode.RPCCodeBlockchainIsDisabled)
		}
		return btcLikeFeeSettings{s.blockchains.BitcoinCash, decimal.NewFromInt(conf.BitcoinCash.Attributes.FeePerByte), conf.BitcoinCash.Network}, nil
	case wconstants.BlockchainTypeDogecoin:
		if !conf.Dogecoin.Enabled {
			return btcLikeFeeSettings{}, rpccode.GetErrorByCode(rpccode.RPCCodeBlockchainIsDisabled)
		}
		return btcLikeFeeSettings{s.blockchains.Dogecoin, decimal.NewFromInt(conf.Dogecoin.Attributes.FeePerByte), conf.Dogecoin.Network}, nil
	default:
		return btcLikeFeeSettings{}, fmt.Errorf("unsupported blockchain: %s", blockchain)
	}
}

// prepareBTCLike checks the fee of transfers from hot wallets. The node may respond slowly or not
// respond at all, so it is called before the lock of Create to not block transfers of other blockchains.
func (s *Service) prepareBTCLike(ctx context.Context, req *CreateTransferRequest) error {
	if !isBTCLike(req.Blockchain) {
		return nil
	}

	// all from addresses have the same wallet type, it is checked in checkTransfer
	wallet, err := s.walletsSvc.CheckWallet(ctx, req.Blockchain, req.FromAddresses[0])
	if err != nil {
		return fmt.Errorf("check wallet from for blockchain %s and address %s: %w", req.Blockchain, req.FromAddresses[0], err)
	}
	if wallet.OwnerID != req.OwnerID {
		return fmt.Errorf("invalid wallet owner %s", req.OwnerID)
	}

	if err := s.checkBTCLikeFee(ctx, req, wallet.WalletType); err != nil {
		return fmt.Errorf("process %s: %w", req.Blockchain, err)
	}
	return nil
}

func (s *Service) checkBTCLikeFee(ctx context.Context, req *CreateTransferRequest, walletFromType constants.WalletType) error {
	settings, err := s.btcLikeFeeSettings(req.Blockchain)
	if err != nil {
		return err
	}

	if walletFromType != constants.WalletTypeHot || settings.network == "testnet" ||
		(!req.FeeMax.Valid && !settings.feePerByte.IsPositive()) {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, btcLikeFeeTimeout)
	defer cancel()

	return checkBTCLikeFeePerByte(ctx, req, settings.estimator, settings.feePerByte)
}

// processBTCLike handle transfer request for btc like blockchains.
// The fee is already checked in prepareBTCLike.
func (s *Service) processBTCLike(ctx context.Context, req *CreateTransferRequest) error {
	// change of a transfer with amount is sent back to the single from address
	if !req.WholeAmount && len(req.FromAddresses) != 1 {
		return fmt.Errorf("only one from address is supported for transfer with amount")
	}

	eg, egCtx := errgroup.WithContext(ctx)
	eg.SetLimit(10)

	// check balances
	for _, fromAddress := range req.FromAddresses {
		eg.Go(func() error {
			balance, err := s.eproxySvc.AddressBalance(egCtx, fromAddress, req.AssetIdentifier, req.Blockchain)
			if err != nil {
				return fmt.Errorf("get balance: %w", err)
			}

			// the fee is paid from the change, so the balance must exceed the amount.
			// For refunds of the native coin the fee is subtracted from the amount
			insufficient := balance.LessThanOrEqual(req.Amount.Decimal)
			if req.feeFromAmount() {
				insufficient = balance.LessThan(req.Amount.Decimal)
			}

			if !req.WholeAmount && insufficient {
				return fmt.Errorf("%w for transfer. required: %s, available: %s", rpccode.GetErrorByCode(rpccode.RPCCodeAddressEmptyBalance), req.Amount.Decimal, balance)
			}

			if req.WholeAmount && !balance.IsPositive() {
				return fmt.Errorf("%w for transfer with whole amount, available: 0", rpccode.GetErrorByCode(rpccode.RPCCodeAddressEmptyBalance))
			}

			// check active transfers with the same from address
			transfersInProcess, err := s.store.Transfers().Find(ctx, FindParams{
				// new transfers include refunds waiting for the cooldown, their funds must not be swept
				StatusesIn:  []string{constants.TransferStatusNew.String(), constants.TransferStatusProcessing.String()},
				FromAddress: &fromAddress,
				Blockchain:  &req.Blockchain,
				Limit:       utils.Pointer(1),
			})
			if err != nil {
				return fmt.Errorf("find transfers: %w", err)
			}

			if len(transfersInProcess) > 0 {
				return fmt.Errorf("%s: %w", fromAddress, rpccode.GetErrorByCode(rpccode.RPCCodeAddressIsTaken))
			}

			return nil
		})
	}

	if err := eg.Wait(); err != nil {
		return fmt.Errorf("check balances on from addresses: %w", err)
	}

	return nil
}

type btcLikeFeeEstimator interface {
	EstimateFeePerByte(ctx context.Context) (decimal.Decimal, error)
}

// checkBTCLikeFeePerByte checks that the fee per byte for the transfer does not exceed
// the max fee from the request or the configured fee per byte.
// It mirrors the fee per byte selection of the btc like transfer FSMs.
func checkBTCLikeFeePerByte(ctx context.Context, req *CreateTransferRequest, feeEstimator btcLikeFeeEstimator, configFeePerByte decimal.Decimal) error {
	feePerByte := req.Fee.Decimal
	if !req.Fee.Valid || !feePerByte.IsPositive() {
		estimated, err := feeEstimator.EstimateFeePerByte(ctx)
		if err != nil {
			return fmt.Errorf("estimate fee per byte: %w", err)
		}

		// node has no estimate yet, the configured fee per byte will be used
		feePerByte = estimated
		if !feePerByte.IsPositive() {
			feePerByte = configFeePerByte
		}
	}

	feeMax := configFeePerByte
	if req.FeeMax.Valid {
		feeMax = req.FeeMax.Decimal
	}

	if feePerByte.GreaterThan(feeMax) {
		return fmt.Errorf("%w: estimated fee per byte is exceeded: %s > %s", rpccode.GetErrorByCode(rpccode.RPCCodeMaxFeeExceeded), feePerByte, feeMax)
	}

	return nil
}
