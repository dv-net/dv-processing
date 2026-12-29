package transfers

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/samber/lo"
	"github.com/shopspring/decimal"

	"github.com/dv-net/dv-processing/internal/constants"
	"github.com/dv-net/dv-processing/internal/services/wallets"
	"github.com/dv-net/dv-processing/internal/store/storecmn"
	"github.com/dv-net/dv-processing/pkg/dbutils/pgtypeutils"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	"github.com/dv-net/dv-processing/rpccode"
	transactionsv2 "github.com/dv-net/dv-proto/gen/go/eproxy/transactions/v2"
)

const refundSourceUniqIndex = "transfers_refund_source_uniq_idx"

// preparePurpose runs purpose-specific checks which require network or database calls
// and sets execute_after / two_factor_confirmed_at. It is called before the global lock.
func (s *Service) preparePurpose(ctx context.Context, req *CreateTransferRequest) error {
	switch req.Purpose {
	case constants.TransferPurposeDefault:
		return nil
	case constants.TransferPurposeWithdrawal:
		return s.prepareWithdrawal(ctx, req)
	case constants.TransferPurposeRefund:
		return s.prepareRefund(ctx, req)
	}

	return fmt.Errorf("unsupported transfer purpose %s", req.Purpose)
}

// prepareWithdrawal checks the owner's TOTP, withdrawals are executed immediately
func (s *Service) prepareWithdrawal(ctx context.Context, req *CreateTransferRequest) error {
	if err := s.validateTOTP(ctx, req); err != nil {
		return err
	}

	now := time.Now()
	req.twoFactorConfirmedAt = &now

	return nil
}

// prepareRefund checks the refunded deposit.
//
// With TOTP the refund is allowed to any external address and is executed immediately.
// Without TOTP the refund is allowed only with the refund_without_totp setting, back to the sender
// of the deposit, and is delayed by the cooldown.
func (s *Service) prepareRefund(ctx context.Context, req *CreateTransferRequest) error {
	senders, err := s.verifyRefundSource(ctx, req)
	if err != nil {
		return err
	}

	exists, err := s.store.Transfers().ExistsActiveRefundBySource(ctx, req.OwnerID, req.Blockchain, pgtypeutils.EncodeText(req.SourceTxHash))
	if err != nil {
		return fmt.Errorf("check active refund: %w", err)
	}

	if exists {
		return fmt.Errorf("refund for deposit %s: %w", *req.SourceTxHash, rpccode.GetErrorByCode(rpccode.RPCCodeRefundAlreadyExists))
	}

	req.refundToSender = isRefundSender(req.Blockchain, senders, req.ToAddresses[0])

	now := time.Now()

	if req.TOTP != "" {
		if err := s.validateTOTP(ctx, req); err != nil {
			return err
		}
		req.twoFactorConfirmedAt = &now
		return nil
	}

	err = s.checkRefundWithoutTOTP(ctx, req, senders)

	// the check of a refund reports that TOTP is required instead of the error
	if req.dryRun && errors.Is(err, rpccode.GetErrorByCode(rpccode.RPCCodeTwoFactorRequired)) {
		req.refundTOTPRequired = true
		return nil
	}

	if err != nil {
		return err
	}

	req.executeAfter = new(now.Add(s.config.Transfers.RefundCooldown))

	return nil
}

// checkRefundWithoutTOTP returns the RPCCodeTwoFactorRequired error if the refund needs the owner's TOTP
func (s *Service) checkRefundWithoutTOTP(ctx context.Context, req *CreateTransferRequest, senders []string) error {
	if !s.config.Transfers.RefundWithoutTOTP {
		return fmt.Errorf("refunds without TOTP are disabled (transfers.refund_without_totp): %w",
			rpccode.GetErrorByCode(rpccode.RPCCodeTwoFactorRequired))
	}

	// a refund to a new address must be confirmed by the owner
	if !req.refundToSender {
		return fmt.Errorf(
			"refund to %s which is not the sender of the deposit: %w",
			req.ToAddresses[0], rpccode.GetErrorByCode(rpccode.RPCCodeTwoFactorRequired),
		)
	}

	return s.checkSignerRefund(ctx, req, senders)
}

// isRefundSender checks if the address is one of the deposit senders.
// EVM addresses are case-insensitive, other blockchains are compared exactly.
func isRefundSender(blockchain wconstants.BlockchainType, senders []string, address string) bool {
	for _, sender := range senders {
		if sender == address || (blockchain.IsEVM() && strings.EqualFold(sender, address)) {
			return true
		}
	}

	return false
}

// validateTOTP requires a TOTP code. dv-signer checks it when the transfer is created
// (ApproveWithdrawal with the transfer id).
func (s *Service) validateTOTP(ctx context.Context, req *CreateTransferRequest) error {
	if req.TOTP == "" {
		return rpccode.GetErrorByCode(rpccode.RPCCodeTwoFactorRequired)
	}

	sf, err := s.signer.SecondFactor(ctx, req.OwnerID)
	if err != nil {
		return fmt.Errorf("signer of owner: %w", err)
	}
	req.secondFactor = sf
	return nil
}

// verifyRefundSource checks that the source tx is a confirmed deposit of the asset
// to the from address and the refund amount does not exceed the deposited amount.
// It returns the sender addresses of the deposit.
func (s *Service) verifyRefundSource(ctx context.Context, req *CreateTransferRequest) ([]string, error) {
	tx, err := s.eproxySvc.GetTransactionInfo(ctx, req.Blockchain, *req.SourceTxHash)
	if err != nil {
		return nil, fmt.Errorf("get source tx %s: %w", *req.SourceTxHash, err)
	}

	invalid := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", rpccode.GetErrorByCode(rpccode.RPCCodeRefundSourceInvalid), fmt.Sprintf(format, args...))
	}

	if tx.Confirmations < constants.GetMinConfirmations(req.Blockchain) {
		return nil, invalid("source tx %s is not confirmed: %d confirmations", tx.Hash, tx.Confirmations)
	}

	fromAddress := req.FromAddresses[0]
	deposited, senders := depositAndSenders(req.Blockchain, tx, fromAddress, req.AssetIdentifier)

	if !deposited.IsPositive() {
		return nil, invalid("source tx %s has no deposit of %s to %s", tx.Hash, req.AssetIdentifier, fromAddress)
	}

	if req.Amount.Decimal.GreaterThan(deposited) {
		return nil, invalid("refund amount %s exceeds deposited amount %s", req.Amount.Decimal, deposited)
	}

	return senders, nil
}

// depositAndSenders sums the deposit of the asset to the address and collects the deposit senders.
//
// Account based blockchains: the sender of the tx and the senders of the transfers to the address.
// TON: the senders of the transfers only.
// Btc like blockchains: the inputs are separate events with the sender only, so every input
// address is a sender (one tx may spend inputs of several addresses).
func depositAndSenders(
	blockchain wconstants.BlockchainType,
	tx *transactionsv2.Transaction,
	address, assetIdentifier string,
) (decimal.Decimal, []string) {
	deposited := decimal.Zero
	senders := make([]string, 0, 2)
	// a TON transaction with a jetton deposit is sent by the jetton wallet of the sender
	if tx.GetAddressFrom() != "" && blockchain != wconstants.BlockchainTypeTON {
		senders = append(senders, tx.GetAddressFrom())
	}

	for _, ev := range tx.GetEvents() {
		if ev.Type == nil || *ev.Type != transactionsv2.EventType_EVENT_TYPE_TRANSFER {
			continue
		}
		if ev.Status != nil && *ev.Status != transactionsv2.EventStatus_EVENT_STATUS_SUCCESS {
			continue
		}

		if blockchain.IsBitcoinLike() && ev.GetAddressTo() == "" {
			if ev.GetAddressFrom() != "" && !slices.Contains(senders, ev.GetAddressFrom()) {
				senders = append(senders, ev.GetAddressFrom())
			}
			continue
		}

		if !strings.EqualFold(ev.GetAddressTo(), address) {
			continue
		}
		if !strings.EqualFold(ev.GetAssetIdentifier(), assetIdentifier) {
			continue
		}

		value, err := decimal.NewFromString(ev.GetValue())
		if err != nil || !value.IsPositive() {
			continue
		}
		deposited = deposited.Add(value)

		if ev.GetAddressFrom() != "" {
			senders = append(senders, ev.GetAddressFrom())
		}
	}

	return deposited, senders
}

// resolveWalletTo sets the destination wallet type. An address which does not belong
// to any wallet is external and allowed for withdrawals and refunds only.
func (s *Service) resolveWalletTo(ctx context.Context, req *CreateTransferRequest) error {
	externalAllowed := req.Purpose == constants.TransferPurposeWithdrawal || req.Purpose == constants.TransferPurposeRefund

	for idx, toAddress := range req.ToAddresses {
		walletType := constants.WalletTypeExternal

		checkResult, err := s.walletsSvc.CheckWallet(ctx, req.Blockchain, toAddress)
		switch {
		case err == nil:
			if checkResult.OwnerID != req.OwnerID {
				return fmt.Errorf("invalid wallet owner %s", req.OwnerID)
			}
			walletType = checkResult.WalletType
		case errors.Is(err, wallets.ErrAddressNotFound) && externalAllowed:
		default:
			return fmt.Errorf("check wallet to for blockchain %s and address %s: %w", req.Blockchain, toAddress, err)
		}

		// withdrawals and refunds to the owner's wallets must use regular transfers
		if externalAllowed && walletType != constants.WalletTypeExternal {
			return fmt.Errorf("%s transfer to the owner's %s wallet is not allowed", req.Purpose, walletType)
		}

		if idx == 0 {
			req.walletToType = walletType
		} else if req.walletToType != walletType {
			return fmt.Errorf("different wallet types in to addresses")
		}
	}

	return nil
}

// convertCreateError maps unique violations to domain errors
func convertCreateError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		if pgErr.ConstraintName == refundSourceUniqIndex {
			return rpccode.GetErrorByCode(rpccode.RPCCodeRefundAlreadyExists)
		}
		return storecmn.ErrAlreadyExists
	}

	if strings.Contains(err.Error(), "unique") {
		return storecmn.ErrAlreadyExists
	}

	return err
}

func encodeTimestamptz(t *time.Time) pgtype.Timestamptz {
	if t == nil {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: *t, Valid: true}
}

type CheckRefundResult struct {
	// EstimatedFee is nil for btc like blockchains: the fee is calculated only on sending
	EstimatedFee  *decimal.Decimal
	FeeFromAmount bool
	ToSender      bool
	// FeeBalance is the native coin balance of the hot wallet paying the fee, set for tokens
	FeeBalance *decimal.Decimal
	// FeeShortage is the native coin to add to the hot wallet to pay the fee, set for tokens
	FeeShortage *decimal.Decimal
	// ActivationRequired - the tron hot wallet is not activated, the fee is not estimated
	ActivationRequired bool
	// TOTPRequired - the refund is created only with the owner's TOTP
	TOTPRequired bool
}

// CheckRefund runs all checks of a refund without creating it: the deposit, the destination
// and that the hot wallet pays the network fee by itself. TOTP is not checked, the result reports
// if it is required.
// A token refund whose fee is not covered by the hot wallet is not an error: the result reports
// the fee shortage or the required activation, the creation of such refund fails.
func (s *Service) CheckRefund(ctx context.Context, req CreateTransferRequest) (*CheckRefundResult, error) {
	req.Purpose = constants.TransferPurposeRefund
	req.TOTP = ""
	req.dryRun = true
	// request id is required by the validation, the transfer is not created
	if req.RequestID == "" {
		req.RequestID = uuid.NewString()
	}

	req.normalize()
	if err := s.normalizeTON(&req); err != nil {
		return nil, fmt.Errorf("invalid request: %w", err)
	}

	if !s.config.Transfers.Enabled {
		return nil, fmt.Errorf("transfers service is disabled")
	}

	if err := req.validate(s.config); err != nil {
		return nil, fmt.Errorf("invalid request: %w", err)
	}

	if err := s.preparePurpose(ctx, &req); err != nil {
		return nil, fmt.Errorf("prepare refund: %w", err)
	}

	if err := s.prepareBTCLike(ctx, &req); err != nil {
		return nil, err
	}

	if _, err := s.checkTransfer(ctx, &req); err != nil {
		return nil, err
	}

	return &CheckRefundResult{
		EstimatedFee:  req.refundEstimatedFee,
		FeeFromAmount: req.feeFromAmount(),
		ToSender:      req.refundToSender,

		FeeBalance:         req.refundFeeBalance,
		FeeShortage:        req.refundFeeShortage,
		ActivationRequired: req.refundActivationRequired,
		TOTPRequired:       req.refundTOTPRequired,
	}, nil
}

// checkSignerRefund refuses a BTC-like refund without TOTP that dv-signer would not
// sign: it proves the sender by the deposit, so the deposit must come from one address
// and its output must still be unspent (the refund spends it). EVM and Tron refunds are
// rate limited by dv-signer instead: they wait for a free slot.
func (s *Service) checkSignerRefund(ctx context.Context, req *CreateTransferRequest, senders []string) error {
	if !req.Blockchain.IsBitcoinLike() {
		return nil
	}

	if unique := lo.Uniq(senders); len(unique) != 1 {
		return fmt.Errorf("deposit %s was sent from %d addresses, refund it with TOTP: %w",
			*req.SourceTxHash, len(unique), rpccode.GetErrorByCode(rpccode.RPCCodeTwoFactorRequired))
	}

	utxos, err := s.eproxySvc.GetUTXO(ctx, req.Blockchain, req.FromAddresses[0])
	if err != nil {
		return fmt.Errorf("get utxo of %s: %w", req.FromAddresses[0], err)
	}
	for _, u := range utxos {
		if strings.EqualFold(u.GetTxHash(), *req.SourceTxHash) {
			return nil
		}
	}
	return fmt.Errorf("deposit %s is already spent from %s, refund it with TOTP: %w",
		*req.SourceTxHash, req.FromAddresses[0], rpccode.GetErrorByCode(rpccode.RPCCodeTwoFactorRequired))
}
