package reference_test

import (
	"context"
	"errors"
	"math/big"
	"testing"

	"github.com/dv-net/dv-processing/internal/models"
	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/signer/reference"
	"github.com/dv-net/dv-processing/pkg/walletsdk/evm"
	"github.com/dv-net/dv-processing/pkg/walletsdk/tron"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/fbsobreira/gotron-sdk/pkg/address"
	"github.com/fbsobreira/gotron-sdk/pkg/proto/core"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

const testMnemonic = "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about"

type fakeOwners map[uuid.UUID]*models.Owner

func (f fakeOwners) GetByID(_ context.Context, id uuid.UUID) (*models.Owner, error) {
	owner, ok := f[id]
	if !ok {
		return nil, errors.New("not found")
	}
	return owner, nil
}

func newTx(chainID *big.Int) *types.Transaction {
	to := common.HexToAddress("0x1111111111111111111111111111111111111111")
	return types.NewTx(&types.DynamicFeeTx{
		ChainID:   chainID,
		Nonce:     3,
		GasFeeCap: big.NewInt(30_000_000_000),
		GasTipCap: big.NewInt(1_000_000_000),
		Gas:       21_000,
		To:        &to,
		Value:     big.NewInt(1),
	})
}

func TestSignEVM(t *testing.T) {
	ownerID := uuid.New()
	owners := fakeOwners{ownerID: {
		ID:         ownerID,
		Mnemonic:   testMnemonic,
		PassPhrase: pgtype.Text{String: "pass", Valid: true},
	}}
	s := reference.New(owners, false, nil)

	address, _, _, err := evm.WalletPubKeyHash(testMnemonic, "pass", 5)
	require.NoError(t, err)
	from := common.HexToAddress(address)

	req := signer.EVMRequest{
		Context:  signer.Context{OwnerID: ownerID, RequestID: "t1", Purpose: signer.PurposeWithdrawal},
		From:     from,
		Sequence: 5,
		Tx:       newTx(big.NewInt(56)),
	}

	t.Run("signs with the key of the sequence", func(t *testing.T) {
		signed, err := s.SignEVM(context.Background(), req)
		require.NoError(t, err)

		sender, err := types.Sender(types.LatestSignerForChainID(big.NewInt(56)), signed)
		require.NoError(t, err)
		require.Equal(t, from, sender)
	})

	t.Run("refuses another sender", func(t *testing.T) {
		r := req
		r.Sequence = 6
		_, err := s.SignEVM(context.Background(), r)
		require.ErrorIs(t, err, signer.ErrSenderMismatch)
	})

	t.Run("refuses a tx without chain id", func(t *testing.T) {
		r := req
		r.Tx = newTx(nil)
		_, err := s.SignEVM(context.Background(), r)
		require.Error(t, err)
	})

	t.Run("unknown owner", func(t *testing.T) {
		r := req
		r.OwnerID = uuid.New()
		_, err := s.SignEVM(context.Background(), r)
		require.Error(t, err)
	})
}

func newTronTx(t *testing.T, owner string) *core.Transaction {
	t.Helper()

	ownerAddr, err := address.Base58ToAddress(owner)
	require.NoError(t, err)
	toAddr, err := address.Base58ToAddress("TLa2f6VPqDgRE67v1736s7bJ8Ray5wYjU7")
	require.NoError(t, err)

	param, err := anypb.New(&core.TransferContract{
		OwnerAddress: ownerAddr.Bytes(),
		ToAddress:    toAddr.Bytes(),
		Amount:       1_500_000,
	})
	require.NoError(t, err)

	return &core.Transaction{RawData: &core.TransactionRaw{
		RefBlockBytes: []byte{0x01, 0x02},
		RefBlockHash:  []byte{1, 2, 3, 4, 5, 6, 7, 8},
		Expiration:    1_800_000_000_000,
		Timestamp:     1_799_999_940_000,
		Contract: []*core.Transaction_Contract{{
			Type:      core.Transaction_Contract_TransferContract,
			Parameter: param,
		}},
	}}
}

func TestSignTron(t *testing.T) {
	ownerID := uuid.New()
	owners := fakeOwners{ownerID: {ID: ownerID, Mnemonic: testMnemonic}}
	s := reference.New(owners, false, nil)

	from, priv, _, err := tron.WalletPubKeyHash(testMnemonic, "", 9) //nolint:forbidigo // reference signing
	require.NoError(t, err)

	req := signer.TronRequest{
		Context:  signer.Context{OwnerID: ownerID, RequestID: "t1", Purpose: signer.PurposeWithdrawal},
		From:     from,
		Sequence: 9,
		Tx:       newTronTx(t, from),
	}

	t.Run("same signature as before the signer", func(t *testing.T) {
		prev := proto.Clone(req.Tx).(*core.Transaction)                //nolint:forcetypeassert
		require.NoError(t, (&tron.Tron{}).SignTransaction(prev, priv)) //nolint:forbidigo // reference signing

		signed, err := s.SignTron(context.Background(), req)
		require.NoError(t, err)

		prevBin, err := proto.Marshal(prev)
		require.NoError(t, err)
		gotBin, err := proto.Marshal(signed)
		require.NoError(t, err)
		require.Equal(t, prevBin, gotBin)

		require.Empty(t, req.Tx.GetSignature(), "the request transaction must stay unsigned")
		require.NoError(t, signer.CheckSignedTron(req.Tx, signed, from))
	})

	t.Run("refuses another sender", func(t *testing.T) {
		r := req
		r.Sequence = 10
		_, err := s.SignTron(context.Background(), r)
		require.ErrorIs(t, err, signer.ErrSenderMismatch)
	})

	t.Run("refuses an empty transaction", func(t *testing.T) {
		r := req
		r.Tx = &core.Transaction{}
		_, err := s.SignTron(context.Background(), r)
		require.Error(t, err)
	})
}
