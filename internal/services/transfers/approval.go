package transfers

import (
	"context"
	"errors"
	"fmt"
	"math/big"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/dv-net/dv-processing/internal/constants"
	"github.com/dv-net/dv-processing/internal/services/owners"
	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/pkg/walletsdk/btc"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

// approval is a transfer to approve in dv-signer with the owner's TOTP: dv-signer
// keeps the TOTP of owners whose keys it holds and checks the code itself.
type approval struct {
	sf         signer.SecondFactor
	ownerID    uuid.UUID
	blockchain wconstants.BlockchainType
	from       string
	to         string
	asset      string
	amount     decimal.Decimal
	code       string
}

// approve approves the transfer in dv-signer: request id is the transfer id, the sign
// context of the transfer carries it.
func (s *Service) approve(ctx context.Context, a approval, transferID uuid.UUID) error {
	w, err := s.withdrawal(ctx, a)
	if err != nil {
		return fmt.Errorf("approve withdrawal: %w", err)
	}
	w.RequestID = transferID.String()

	if _, err := a.sf.ApproveWithdrawal(ctx, w); err != nil {
		return fmt.Errorf("approve withdrawal in dv-signer: %w", owners.TOTPError(err))
	}
	return nil
}

func (s *Service) withdrawal(ctx context.Context, a approval) (signer.Withdrawal, error) {
	sequence, err := s.walletsSvc.GetSequenceByWalletType(ctx, constants.WalletTypeHot, a.ownerID, a.blockchain, a.from)
	if err != nil {
		return signer.Withdrawal{}, fmt.Errorf("sequence of %s: %w", a.from, err)
	}
	if sequence < 0 {
		return signer.Withdrawal{}, fmt.Errorf("negative sequence of %s", a.from)
	}

	addressType, err := s.addressType(a.blockchain, a.from)
	if err != nil {
		return signer.Withdrawal{}, err
	}

	amount, err := s.smallestUnits(ctx, a.blockchain, a.asset, a.amount)
	if err != nil {
		return signer.Withdrawal{}, err
	}

	token := a.asset
	if a.asset == a.blockchain.GetAssetIdentifier() {
		token = ""
	}

	return signer.Withdrawal{
		Blockchain: a.blockchain,
		From: signer.Derivation{
			Blockchain:  a.blockchain,
			AddressType: addressType,
			Sequence:    uint32(sequence),
		},
		Destination: a.to,
		Token:       token,
		Amount:      amount,
		Code:        a.code,
	}, nil
}

// addressType is the walletsdk address type of a BTC or LTC address: their keys are
// derived per type. Other blockchains have one type.
func (s *Service) addressType(blockchain wconstants.BlockchainType, address string) (string, error) {
	switch blockchain { //nolint:exhaustive // one address type
	case wconstants.BlockchainTypeBitcoin:
		if s.blockchains.Bitcoin == nil {
			return "", errors.New("bitcoin is not enabled")
		}
		t, err := s.blockchains.Bitcoin.WalletSDK.DecodeAddressType(address)
		if err != nil {
			return "", fmt.Errorf("address type of %s: %w", address, err)
		}
		return string(t), nil
	case wconstants.BlockchainTypeLitecoin:
		if s.blockchains.Litecoin == nil {
			return "", errors.New("litecoin is not enabled")
		}
		t, err := s.blockchains.Litecoin.WalletSDK.DecodeAddressType(address)
		if err != nil {
			return "", fmt.Errorf("address type of %s: %w", address, err)
		}
		return string(t), nil
	default:
		return "", nil
	}
}

// smallestUnits converts the amount of the asset to its smallest units, rounded up: the
// approval is the most the transaction may send.
func (s *Service) smallestUnits(ctx context.Context, blockchain wconstants.BlockchainType, asset string, amount decimal.Decimal) (*big.Int, error) {
	var units decimal.Decimal
	if blockchain.IsBitcoinLike() {
		// BTC, LTC, BCH and DOGE have 8 decimals
		units = amount.Mul(decimal.NewFromInt(btc.AssetDecimals))
	} else {
		decimals, err := s.eproxySvc.AssetDecimals(ctx, blockchain, asset)
		if err != nil {
			return nil, fmt.Errorf("decimals of %s: %w", asset, err)
		}
		units = amount.Shift(int32(decimals)) //nolint:gosec // token decimals are small
	}

	units = units.Ceil()
	if !units.IsPositive() {
		return nil, fmt.Errorf("amount %s is not positive", amount)
	}
	return units.BigInt(), nil
}
