package signctx

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dv-net/dv-processing/internal/constants"
	"github.com/dv-net/dv-processing/internal/models"
	"github.com/dv-net/dv-processing/internal/services/wallets"
	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	"github.com/google/uuid"
)

type Wallets interface {
	CheckWallet(ctx context.Context, blockchain wconstants.BlockchainType, address string) (*wallets.CheckWalletResult, error)
	GetSequenceByWalletType(
		ctx context.Context,
		walletType constants.WalletType,
		ownerID uuid.UUID,
		blockchain wconstants.BlockchainType,
		address string,
	) (int32, error)
	ColdList(ctx context.Context, ownerID uuid.UUID, blockchain wconstants.BlockchainType) (*signer.ColdList, error)
}

func Owned(
	ctx context.Context,
	w Wallets,
	ownerID uuid.UUID,
	blockchain wconstants.BlockchainType,
	address string,
) (*signer.Derivation, constants.WalletType, error) {
	check, err := w.CheckWallet(ctx, blockchain, address)
	if errors.Is(err, wallets.ErrAddressNotFound) {
		return nil, constants.WalletTypeExternal, nil
	}
	if err != nil {
		return nil, "", fmt.Errorf("check wallet %s: %w", address, err)
	}

	if check.OwnerID != ownerID {
		return nil, constants.WalletTypeExternal, nil
	}

	switch check.WalletType {
	case constants.WalletTypeHot, constants.WalletTypeProcessing:
		sequence, err := w.GetSequenceByWalletType(ctx, check.WalletType, ownerID, blockchain, address)
		if err != nil {
			return nil, "", fmt.Errorf("get sequence of %s: %w", address, err)
		}

		return &signer.Derivation{
			Blockchain: blockchain,
			Sequence:   uint32(sequence), //nolint:gosec
		}, check.WalletType, nil
	default:
		return nil, check.WalletType, nil
	}
}

func ToOwned(
	ctx context.Context,
	w Wallets,
	transfer *models.Transfer,
	blockchain wconstants.BlockchainType,
	purpose signer.Purpose,
	address string,
) (signer.Context, error) {
	derivation, _, err := Owned(ctx, w, transfer.OwnerID, blockchain, address)
	if err != nil {
		return signer.Context{}, err
	}

	return signer.Context{
		OwnerID:          transfer.OwnerID,
		RequestID:        transfer.ID.String(),
		Purpose:          purpose,
		OwnedDestination: derivation,
	}, nil
}

func Transfer(ctx context.Context, w Wallets, transfer *models.Transfer, blockchain wconstants.BlockchainType) (signer.Context, error) {
	sctx := signer.Context{
		OwnerID:   transfer.OwnerID,
		RequestID: transfer.ID.String(),
	}

	derivation, walletType, err := Owned(ctx, w, transfer.OwnerID, blockchain, transfer.GetToAddress())
	if err != nil {
		return signer.Context{}, err
	}

	if transfer.WalletFromType == constants.WalletTypeHot &&
		(walletType == constants.WalletTypeCold || walletType == constants.WalletTypeProcessing) {
		if sctx.ColdList, err = coldList(ctx, w, transfer, blockchain); err != nil {
			return signer.Context{}, err
		}
	}

	switch {
	case derivation != nil:
		sctx.Purpose = signer.PurposeSweep
		sctx.OwnedDestination = derivation
	case walletType == constants.WalletTypeCold:
		sctx.Purpose = signer.PurposeColdTransfer
	case transfer.WalletFromType == constants.WalletTypeProcessing:
		sctx.Purpose = signer.PurposePayout
	case transfer.IsRefund() && !transfer.TwoFactorConfirmedAt.Valid:
		// to the deposit sender without TOTP: dv-signer proves the sender of BTC-like
		// deposits and rate limits EVM and Tron refunds
		sctx.Purpose = signer.PurposeRefund
		sctx.RefundSourceTx = transfer.SourceTxHash.String
	case transfer.Purpose == constants.TransferPurposeWithdrawal, transfer.IsRefund():
		// approved with TOTP (ApproveWithdrawal with the transfer id)
		sctx.Purpose = signer.PurposeWithdrawal
	}

	return sctx, nil
}

// coldList returns the owner's attested cold list: dv-signer signs hot -> cold and
// hot -> processing only to its addresses. A list that is not active yet (cold_list_delay
// after a change) makes the transfer wait as for an unavailable signer.
func coldList(ctx context.Context, w Wallets, transfer *models.Transfer, blockchain wconstants.BlockchainType) (*signer.ColdList, error) {
	list, err := w.ColdList(ctx, transfer.OwnerID, blockchain)
	if err != nil {
		return nil, fmt.Errorf("cold list: %w", err)
	}
	if list != nil && !list.Active(time.Now()) {
		return nil, fmt.Errorf("%w: the cold wallet list is active from %s", signer.ErrUnavailable, list.ActiveFrom.UTC().Format(time.RFC3339))
	}
	return list, nil
}
