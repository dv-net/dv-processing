package transfers

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/dv-net/dv-processing/internal/blockchains"
	"github.com/dv-net/dv-processing/internal/config"
	"github.com/dv-net/dv-processing/internal/constants"
	"github.com/dv-net/dv-processing/internal/eproxy"
	"github.com/dv-net/dv-processing/internal/models"
	"github.com/dv-net/dv-processing/internal/services/wallets"
	"github.com/dv-net/dv-processing/internal/store"
	"github.com/dv-net/dv-processing/internal/store/repos"
	"github.com/dv-net/dv-processing/internal/store/repos/repo_transfers"
	"github.com/dv-net/dv-processing/internal/store/repos/repo_wallets_hot"
	"github.com/dv-net/dv-processing/pkg/utils"
	"github.com/dv-net/dv-processing/pkg/walletsdk/btc"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	"github.com/dv-net/dv-processing/rpccode"
	transactionsv2 "github.com/dv-net/dv-proto/gen/go/eproxy/transactions/v2"
	"github.com/dv-net/dv-proto/gen/go/eproxy/transactions/v2/transactionsv2connect"
	"github.com/dv-net/mx/clients/connectrpc_client"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func btcFeeService(t *testing.T, h http.HandlerFunc) *Service {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	conf := &config.Config{}
	conf.Blockchain.Bitcoin.Enabled = true
	conf.Blockchain.Bitcoin.Network = "mainnet"
	conf.Blockchain.Bitcoin.Attributes.FeePerByte = 7
	conf.Blockchain.Bitcoin.Node.Address = strings.TrimPrefix(srv.URL, "http://")

	node, err := btc.NewBTC(conf.Blockchain.Bitcoin.ConvertToSDKConfig(constants.ProcessingIdentity{}), nil)
	require.NoError(t, err)
	return &Service{config: conf, blockchains: &blockchains.Blockchains{Bitcoin: node}}
}

func TestCheckBTCLikeFee(t *testing.T) {
	calls := 0
	rate := "0.00001"
	s := btcFeeService(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		_, _ = io.WriteString(w, `{"result":{"feerate":`+rate+`}}`)
	})
	req := &CreateTransferRequest{Blockchain: wconstants.BlockchainTypeBitcoin}

	require.NoError(t, s.checkBTCLikeFee(t.Context(), req, constants.WalletTypeHot))
	require.Equal(t, 1, calls)

	// 8 sat/byte is above the limit from the config
	rate = "0.00008"
	err := s.checkBTCLikeFee(t.Context(), req, constants.WalletTypeHot)
	require.ErrorIs(t, err, rpccode.GetErrorByCode(rpccode.RPCCodeMaxFeeExceeded))

	// the limit from the request has priority
	req.FeeMax = decimal.NewNullDecimal(decimal.NewFromInt(9))
	require.NoError(t, s.checkBTCLikeFee(t.Context(), req, constants.WalletTypeHot))

	// the node is not asked for processing wallets
	calls = 0
	require.NoError(t, s.checkBTCLikeFee(t.Context(), req, constants.WalletTypeProcessing))
	require.Zero(t, calls)

	req.Blockchain = wconstants.BlockchainTypeLitecoin
	err = s.checkBTCLikeFee(t.Context(), req, constants.WalletTypeHot)
	require.ErrorIs(t, err, rpccode.GetErrorByCode(rpccode.RPCCodeBlockchainIsDisabled))
}

func TestCheckBTCLikeFeeNodeHangs(t *testing.T) {
	defaultTimeout := btcLikeFeeTimeout
	btcLikeFeeTimeout = 300 * time.Millisecond
	defer func() { btcLikeFeeTimeout = defaultTimeout }()

	stop := make(chan struct{})
	s := btcFeeService(t, func(http.ResponseWriter, *http.Request) { <-stop })
	defer close(stop)

	start := time.Now()
	err := s.checkBTCLikeFee(t.Context(), &CreateTransferRequest{Blockchain: wconstants.BlockchainTypeBitcoin}, constants.WalletTypeHot)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Less(t, time.Since(start), 5*time.Second)
}

type refundStore struct {
	store.IStore
	hotWallet *models.HotWallet
}

func (s refundStore) Transfers(...repos.Option) repo_transfers.ICustomQuerier {
	return refundTransfers{}
}
func (s refundStore) Wallets() repos.IWallets { return refundWallets{hotWallet: s.hotWallet} }

type refundTransfers struct{ repo_transfers.ICustomQuerier }

func (refundTransfers) ExistsActiveRefundBySource(context.Context, uuid.UUID, wconstants.BlockchainType, pgtype.Text) (bool, error) {
	return false, nil
}

type refundWallets struct {
	repos.IWallets
	hotWallet *models.HotWallet
}

func (w refundWallets) Hot(...repos.Option) repo_wallets_hot.ICustomQuerier {
	return refundHotWallets{hotWallet: w.hotWallet}
}

type refundHotWallets struct {
	repo_wallets_hot.ICustomQuerier
	hotWallet *models.HotWallet
}

func (w refundHotWallets) GetByBlockchainAndAddress(context.Context, wconstants.BlockchainType, string) (*models.HotWallet, error) {
	return w.hotWallet, nil
}

type refundDeposit struct {
	transactionsv2connect.UnimplementedTransactionsServiceHandler
	tx *transactionsv2.Transaction
}

func (d refundDeposit) GetInfo(context.Context, *connect.Request[transactionsv2.GetInfoRequest]) (*connect.Response[transactionsv2.GetInfoResponse], error) {
	return connect.NewResponse(&transactionsv2.GetInfoResponse{Transaction: d.tx}), nil
}

// The check of a refund must refuse the fee that the creation of the refund refuses.
func TestCheckRefundBTCLikeFee(t *testing.T) {
	const (
		hot    = "1A1zP1eP5QGefi2DMPTfTL5SLmv7DivfNa"
		sender = "3J98t1WpEZ73CNmQviecrnyiWrnqRhWNLy"
	)
	blockchain := wconstants.BlockchainTypeBitcoin
	asset := blockchain.GetAssetIdentifier()
	ownerID := uuid.New()

	// 8 sat/byte is above the limit from the config
	s := btcFeeService(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"result":{"feerate":0.00008}}`)
	})
	s.config.Transfers.Enabled = true
	s.store = refundStore{hotWallet: &models.HotWallet{OwnerID: ownerID}}
	s.walletsSvc = wallets.New(nil, s.config, s.store, nil, nil, nil, nil, nil)

	mux := http.NewServeMux()
	mux.Handle(transactionsv2connect.NewTransactionsServiceHandler(refundDeposit{tx: &transactionsv2.Transaction{
		Confirmations: constants.GetMinConfirmations(blockchain),
		Events: []*transactionsv2.Event{
			transferEvent(sender, "", asset, "1"),
			transferEvent("", hot, asset, "1"),
		},
	}}))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := context.WithValue(t.Context(), constants.ProcessingIDParamName, "id")
	ctx = context.WithValue(ctx, constants.ProcessingVersionParamName, "version")
	var err error
	s.eproxySvc, err = eproxy.New(ctx, connectrpc_client.Config{Addr: srv.URL}, nil)
	require.NoError(t, err)

	_, err = s.CheckRefund(t.Context(), CreateTransferRequest{
		OwnerID:         ownerID,
		Blockchain:      blockchain,
		FromAddresses:   []string{hot},
		ToAddresses:     []string{sender},
		AssetIdentifier: asset,
		Amount:          decimal.NewNullDecimal(decimal.NewFromInt(1)),
		SourceTxHash:    utils.Pointer(strings.Repeat("a", 64)),
	})
	require.ErrorIs(t, err, rpccode.GetErrorByCode(rpccode.RPCCodeMaxFeeExceeded))
}

// Without the refund_without_totp setting a refund needs TOTP in every network.
func TestPrepareRefundWithoutTOTP(t *testing.T) {
	const cooldown = 6 * time.Hour
	sourceHash := strings.Repeat("a", 64)

	for _, tt := range []struct {
		blockchain  wconstants.BlockchainType
		hot, sender string
	}{
		{wconstants.BlockchainTypeBitcoin, "1A1zP1eP5QGefi2DMPTfTL5SLmv7DivfNa", "3J98t1WpEZ73CNmQviecrnyiWrnqRhWNLy"},
		{wconstants.BlockchainTypeEthereum, "0x1111111111111111111111111111111111111111", "0x2222222222222222222222222222222222222222"},
		{wconstants.BlockchainTypeTron, "TJRabPrwbZy45sbavfcjinPJC18kjpRTv8", "TLyqzVGLV1srkB7dToTAEqgDSfPtXRJZYH"},
		{wconstants.BlockchainTypeTON, "hot", "sender"},
	} {
		t.Run(tt.blockchain.String(), func(t *testing.T) {
			asset := tt.blockchain.GetAssetIdentifier()
			events := []*transactionsv2.Event{transferEvent(tt.sender, tt.hot, asset, "1")}
			if tt.blockchain.IsBitcoinLike() {
				events = []*transactionsv2.Event{transferEvent(tt.sender, "", asset, "1"), transferEvent("", tt.hot, asset, "1")}
			}

			mux := http.NewServeMux()
			mux.Handle(transactionsv2connect.NewTransactionsServiceHandler(refundDeposit{tx: &transactionsv2.Transaction{
				Hash: sourceHash, Confirmations: constants.GetMinConfirmations(tt.blockchain), Events: events,
			}}))
			srv := httptest.NewServer(mux)
			t.Cleanup(srv.Close)

			ctx := context.WithValue(t.Context(), constants.ProcessingIDParamName, "id")
			ctx = context.WithValue(ctx, constants.ProcessingVersionParamName, "version")
			proxy, err := eproxy.New(ctx, connectrpc_client.Config{Addr: srv.URL}, nil)
			require.NoError(t, err)

			s := &Service{config: &config.Config{}, store: refundStore{}, eproxySvc: proxy}
			s.config.Transfers.RefundCooldown = cooldown
			request := func() *CreateTransferRequest {
				return &CreateTransferRequest{
					Blockchain: tt.blockchain, FromAddresses: []string{tt.hot}, ToAddresses: []string{tt.sender},
					AssetIdentifier: asset, Amount: decimal.NewNullDecimal(decimal.NewFromInt(1)), SourceTxHash: &sourceHash,
				}
			}

			req := request()
			require.ErrorIs(t, s.prepareRefund(ctx, req), rpccode.GetErrorByCode(rpccode.RPCCodeTwoFactorRequired))
			require.Nil(t, req.executeAfter)

			// the check of a refund does not need TOTP
			req = request()
			req.dryRun = true
			require.NoError(t, s.prepareRefund(ctx, req))
			require.True(t, req.refundToSender)
			require.True(t, req.refundTOTPRequired)

			if tt.blockchain.IsBitcoinLike() {
				return // needs the unspent outputs of the explorer
			}
			s.config.Transfers.RefundWithoutTOTP = true
			req = request()
			req.dryRun = true
			require.NoError(t, s.prepareRefund(ctx, req))
			require.False(t, req.refundTOTPRequired)

			// to another address TOTP is always required
			req = request()
			req.dryRun, req.ToAddresses = true, []string{"other"}
			require.NoError(t, s.prepareRefund(ctx, req))
			require.False(t, req.refundToSender)
			require.True(t, req.refundTOTPRequired)

			req = request()
			require.NoError(t, s.prepareRefund(ctx, req))
			require.NotNil(t, req.executeAfter)
			require.WithinDuration(t, time.Now().Add(cooldown), *req.executeAfter, time.Minute)
		})
	}
}
