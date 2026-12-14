package signctx_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/dv-net/dv-processing/internal/constants"
	"github.com/dv-net/dv-processing/internal/fsm/signctx"
	"github.com/dv-net/dv-processing/internal/models"
	"github.com/dv-net/dv-processing/internal/services/wallets"
	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

type fakeWallets struct {
	owner uuid.UUID
	types map[string]constants.WalletType
	list  *signer.ColdList
}

func (f fakeWallets) CheckWallet(_ context.Context, _ wconstants.BlockchainType, address string) (*wallets.CheckWalletResult, error) {
	t, ok := f.types[address]
	if !ok {
		return nil, wallets.ErrAddressNotFound
	}
	return &wallets.CheckWalletResult{WalletType: t, OwnerID: f.owner}, nil
}

func (f fakeWallets) GetSequenceByWalletType(context.Context, constants.WalletType, uuid.UUID, wconstants.BlockchainType, string) (int32, error) {
	return 4, nil
}

func (f fakeWallets) ColdList(context.Context, uuid.UUID, wconstants.BlockchainType) (*signer.ColdList, error) {
	return f.list, nil
}

func TestTransferPurpose(t *testing.T) {
	owner := uuid.New()
	w := fakeWallets{owner: owner, types: map[string]constants.WalletType{
		"cold": constants.WalletTypeCold, "proc": constants.WalletTypeProcessing, "hot": constants.WalletTypeHot,
	}}
	transfer := func(purpose constants.TransferPurpose, to string, totp bool) *models.Transfer {
		tr := &models.Transfer{ID: uuid.New(), OwnerID: owner, Purpose: purpose, WalletFromType: constants.WalletTypeHot,
			ToAddresses: []string{to}, SourceTxHash: pgtype.Text{String: "abc", Valid: purpose == constants.TransferPurposeRefund}}
		if totp {
			tr.TwoFactorConfirmedAt = pgtype.Timestamptz{Time: time.Now(), Valid: true}
		}
		return tr
	}
	ctx := context.Background()

	sc, err := signctx.Transfer(ctx, w, transfer(constants.TransferPurposeRefund, "ext", false), wconstants.BlockchainTypeBitcoin)
	require.NoError(t, err)
	require.Equal(t, signer.PurposeRefund, sc.Purpose)
	require.Equal(t, "abc", sc.RefundSourceTx)

	sc, err = signctx.Transfer(ctx, w, transfer(constants.TransferPurposeRefund, "ext", true), wconstants.BlockchainTypeEthereum)
	require.NoError(t, err)
	require.Equal(t, signer.PurposeWithdrawal, sc.Purpose, "a refund confirmed with TOTP uses its approval")
	require.Empty(t, sc.RefundSourceTx)

	sc, err = signctx.Transfer(ctx, w, transfer(constants.TransferPurposeWithdrawal, "ext", true), wconstants.BlockchainTypeEthereum)
	require.NoError(t, err)
	require.Equal(t, signer.PurposeWithdrawal, sc.Purpose)

	// hot -> cold and hot -> processing carry the cold list; a list not active yet waits
	w.list = &signer.ColdList{ActiveFrom: time.Now().Add(-time.Minute)}
	sc, err = signctx.Transfer(ctx, w, transfer(constants.TransferPurposeDefault, "cold", false), wconstants.BlockchainTypeEthereum)
	require.NoError(t, err)
	require.Equal(t, signer.PurposeColdTransfer, sc.Purpose)
	require.Same(t, w.list, sc.ColdList)

	sc, err = signctx.Transfer(ctx, w, transfer(constants.TransferPurposeDefault, "proc", false), wconstants.BlockchainTypeEthereum)
	require.NoError(t, err)
	require.Equal(t, signer.PurposeSweep, sc.Purpose)
	require.Same(t, w.list, sc.ColdList)

	sc, err = signctx.Transfer(ctx, w, transfer(constants.TransferPurposeDefault, "hot", false), wconstants.BlockchainTypeEthereum)
	require.NoError(t, err)
	require.Nil(t, sc.ColdList, "hot -> hot needs no list")

	w.list = &signer.ColdList{ActiveFrom: time.Now().Add(time.Hour)}
	_, err = signctx.Transfer(ctx, w, transfer(constants.TransferPurposeDefault, "cold", false), wconstants.BlockchainTypeEthereum)
	require.True(t, errors.Is(err, signer.ErrUnavailable), "%v", err)
}
