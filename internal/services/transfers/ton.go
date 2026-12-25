package transfers

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/dv-net/dv-processing/internal/constants"
	"github.com/dv-net/dv-processing/internal/store/repos"
	"github.com/dv-net/dv-processing/internal/store/repos/repo_transfers"
	"github.com/dv-net/dv-processing/internal/store/storecmn"
	"github.com/dv-net/dv-processing/pkg/walletsdk/ton"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	"github.com/dv-net/dv-processing/rpccode"
	transactionsv2 "github.com/dv-net/dv-proto/gen/go/eproxy/transactions/v2"
)

// normalizeTON rewrites the addresses of a TON request, which have several forms, into the
// ones wallets and assets are stored in, and refuses addresses of another network.
func (s *Service) normalizeTON(req *CreateTransferRequest) error {
	if req.Blockchain != wconstants.BlockchainTypeTON {
		return nil
	}

	sdk := s.walletsSvc.SDK().TON
	normalize := func(addresses []string) ([]string, error) {
		res := make([]string, len(addresses))
		for i, address := range addresses {
			if !sdk.ValidateAddress(address) {
				return nil, fmt.Errorf("invalid address: %s", address)
			}
			normalized, err := sdk.NormalizeAddress(address)
			if err != nil {
				return nil, fmt.Errorf("invalid address %s: %w", address, err)
			}
			res[i] = normalized
		}
		return res, nil
	}

	var err error
	if req.FromAddresses, err = normalize(req.FromAddresses); err != nil {
		return err
	}
	if req.ToAddresses, err = normalize(req.ToAddresses); err != nil {
		return err
	}

	if req.AssetIdentifier == "" || req.AssetIdentifier == req.Blockchain.GetAssetIdentifier() {
		return nil
	}
	if !sdk.ValidateAddress(req.AssetIdentifier) {
		return fmt.Errorf("invalid asset identifier: %s", req.AssetIdentifier)
	}
	master, err := ton.ParseAddress(req.AssetIdentifier)
	if err != nil {
		return fmt.Errorf("invalid asset identifier %s: %w", req.AssetIdentifier, err)
	}
	req.AssetIdentifier = master.RawString()
	return nil
}

func (r *CreateTransferRequest) validateTON() error {
	if r.Kind != nil {
		return fmt.Errorf("kind is not supported for the %s blockchain", r.Blockchain)
	}
	return nil
}

// processTON handles a transfer request for TON. Fees are constants, see ton.TransferFee:
// what is not spent stays on the wallet or returns to the processing one.
func (s *Service) processTON(ctx context.Context, req *CreateTransferRequest) error {
	if !s.config.Blockchain.TON.Enabled {
		return rpccode.GetErrorByCode(rpccode.RPCCodeBlockchainIsDisabled)
	}

	from, baseAsset := req.FromAddresses[0], req.Blockchain.GetAssetIdentifier()
	native := req.AssetIdentifier == baseAsset

	fee := decimal.NewFromBigInt(ton.JettonTransferCost, -ton.AssetDecimals)
	if native {
		fee = decimal.NewFromBigInt(ton.TransferFee, -ton.AssetDecimals)
	}
	if req.FeeMax.Valid && fee.GreaterThan(req.FeeMax.Decimal) {
		return fmt.Errorf("%w: fee is exceeded: %s > %s", rpccode.GetErrorByCode(rpccode.RPCCodeMaxFeeExceeded), fee, req.FeeMax.Decimal)
	}

	balance, err := s.eproxySvc.AddressBalance(ctx, from, req.AssetIdentifier, req.Blockchain)
	if err != nil {
		return fmt.Errorf("get wallet [%s] balance: %w", from, err)
	}

	// the fee of whole amount transfers and refunds of GRAM is subtracted from the amount
	required := req.Amount.Decimal
	switch {
	case req.WholeAmount && native:
		required = fee
	case native && !req.feeFromAmount():
		required = required.Add(fee)
	}
	if balance.LessThan(required) || (req.WholeAmount && balance.LessThanOrEqual(required)) {
		return fmt.Errorf("%w for transfer. required: %s, available: %s", rpccode.GetErrorByCode(rpccode.RPCCodeAddressEmptyBalance), required, balance)
	}

	transfersInProgress, err := s.store.Transfers().Find(ctx, FindParams{
		StatusesNotIn: []string{
			constants.TransferStatusCompleted.String(),
			constants.TransferStatusFailed.String(),
			constants.TransferStatusCanceled.String(),
		},
		FromAddress: &from,
		Blockchain:  &req.Blockchain,
	})
	if err != nil {
		return fmt.Errorf("find transfers: %w", err)
	}
	if len(transfersInProgress) > 0 {
		return rpccode.GetErrorByCode(rpccode.RPCCodeAddressIsTaken)
	}

	if req.feeFromAmount() {
		req.stateData = map[string]any{stateKeyRefundEstimatedFee: fee}
		req.refundEstimatedFee = &fee
		if req.Amount.Decimal.LessThanOrEqual(fee) {
			return fmt.Errorf("%w: refund amount %s does not cover fee %s", rpccode.GetErrorByCode(rpccode.RPCCodeRefundInsufficientFee), req.Amount.Decimal, fee)
		}
		return nil
	}
	if native {
		return nil
	}
	return s.checkTONJettonFee(ctx, req, fee)
}

// checkTONJettonFee checks that there is GRAM to pay for a jetton transfer: on the sender,
// or on the processing wallet, which tops up hot wallets except for refunds.
func (s *Service) checkTONJettonFee(ctx context.Context, req *CreateTransferRequest, fee decimal.Decimal) error {
	baseAsset := req.Blockchain.GetAssetIdentifier()
	balance, err := s.eproxySvc.AddressBalance(ctx, req.FromAddresses[0], baseAsset, req.Blockchain)
	if err != nil {
		return fmt.Errorf("get wallet %s balance: %w", baseAsset, err)
	}
	shortage := decimal.Max(fee.Sub(balance), decimal.Zero)

	if req.Purpose == constants.TransferPurposeRefund {
		req.stateData = map[string]any{stateKeyRefundEstimatedFee: fee}
		req.refundEstimatedFee, req.refundFeeBalance, req.refundFeeShortage = &fee, &balance, &shortage
		// the check of a refund reports the shortage instead of the error
		if shortage.IsPositive() && !req.dryRun {
			return fmt.Errorf("%w: %s balance %s, fee %s", rpccode.GetErrorByCode(rpccode.RPCCodeRefundInsufficientFee), baseAsset, balance, fee)
		}
		return nil
	}

	if !shortage.IsPositive() {
		return nil
	}
	if req.walletFromType != constants.WalletTypeHot {
		return fmt.Errorf("%w %s: fee %s / balance %s", rpccode.GetErrorByCode(rpccode.RPCCodeNotEnoughBalance), baseAsset, fee, balance)
	}

	processing, err := s.walletsSvc.Processing().GetByBlockchain(ctx, req.OwnerID, req.Blockchain)
	if err != nil {
		return fmt.Errorf("get processing wallet: %w", err)
	}
	processingBalance, err := s.eproxySvc.AddressBalance(ctx, processing.Address, baseAsset, req.Blockchain)
	if err != nil {
		return fmt.Errorf("get processing wallet balance: %w", err)
	}

	// the hot wallet gets a fee more for the transaction that credits it, the processing
	// wallet pays a fee for sending
	transferFee := decimal.NewFromBigInt(ton.TransferFee, -ton.AssetDecimals)
	need := shortage.Add(transferFee)
	req.stateData = map[string]any{"need_fee_amount": need}
	if processingBalance.LessThan(need.Add(transferFee)) {
		return fmt.Errorf("%w %s on processing wallet: fee %s / transfer cost %s / balance %s",
			rpccode.GetErrorByCode(rpccode.RPCCodeNotEnoughBalance), baseAsset, need, transferFee, processingBalance)
	}
	return nil
}

// IsTONDeliveryPending tells whether the event of the transaction hash belongs to a transfer
// that does not know the hash yet.
//
// The transaction that credits the recipient is made by the network after the one that is sent,
// so the scanner may report it before the transfer finds it and replaces the hash of its message.
func (s *Service) IsTONDeliveryPending(ctx context.Context, ownerID uuid.UUID, hash string, event *transactionsv2.Event, opts ...repos.Option) (bool, error) {
	_, err := s.GetByTxHashAndOwnerID(ctx, hash, ownerID, opts...)
	if err == nil {
		return false, nil
	}
	if !errors.Is(err, storecmn.ErrNotFound) {
		return false, fmt.Errorf("get transfer by tx hash and owner id: %w", err)
	}

	pending, err := s.store.Transfers(opts...).ExistsUndeliveredTON(ctx, repo_transfers.ExistsUndeliveredTONParams{
		OwnerID:         ownerID,
		FromAddress:     event.GetAddressFrom(),
		ToAddress:       event.GetAddressTo(),
		AssetIdentifier: event.GetAssetIdentifier(),
	})
	if err != nil {
		return false, fmt.Errorf("find undelivered ton transfer: %w", err)
	}
	return pending, nil
}
