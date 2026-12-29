package fsmton

import (
	"context"
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // TOTP
	"crypto/sha256"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"math/big"
	"os"
	"testing"
	"time"

	transactionsv2 "github.com/dv-net/dv-proto/gen/go/eproxy/transactions/v2"
	"github.com/dv-net/go-bip39"
	"github.com/dv-net/mx/logger"
	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dv-net/dv-processing/internal/blockchains"
	"github.com/dv-net/dv-processing/internal/config"
	"github.com/dv-net/dv-processing/internal/constants"
	"github.com/dv-net/dv-processing/internal/dispatcher"
	"github.com/dv-net/dv-processing/internal/eproxy"
	"github.com/dv-net/dv-processing/internal/models"
	"github.com/dv-net/dv-processing/internal/services/baseservices"
	"github.com/dv-net/dv-processing/internal/services/owners"
	"github.com/dv-net/dv-processing/internal/services/transfers"
	"github.com/dv-net/dv-processing/internal/services/wallets"
	"github.com/dv-net/dv-processing/internal/store"
	"github.com/dv-net/dv-processing/pkg/postgres"
	"github.com/dv-net/dv-processing/pkg/walletsdk"
	"github.com/dv-net/dv-processing/pkg/walletsdk/ton"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	"github.com/dv-net/dv-processing/rpccode"
)

func fromUnits(units *big.Int, decimals int32) string {
	return decimal.NewFromBigInt(units, -decimals).String()
}

type env struct {
	t     *testing.T
	ctx   context.Context //nolint:containedctx // test
	l     logger.ExtendedLogger
	st    store.IStore
	bs    baseservices.IBaseServices
	chain *fakeChain
}

type owner struct {
	id         uuid.UUID
	secret     string
	processing string
}

// TestE2ETransfers sends TON transfers of all kinds: the transfers are created by the
// service and signed by a real dv-signer, the messages are executed by a fake network. The
// environment is that of TestE2ETONEnabledLater, dv-signer has processing_payout enabled.
func TestE2ETransfers(t *testing.T) {
	addr := os.Getenv("DV_PG_E2E_ADDR")
	if addr == "" || os.Getenv("DV_SIGNER_E2E_ADDR") == "" {
		t.Skip("DV_PG_E2E_ADDR or DV_SIGNER_E2E_ADDR is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	ctx = context.WithValue(ctx, constants.ProcessingIDParamName, "e2e")
	ctx = context.WithValue(ctx, constants.ProcessingVersionParamName, "0.0.0")
	l := logger.NewExtended()

	psql, err := postgres.New(ctx, postgres.Config{
		Addr: addr, User: os.Getenv("DV_PG_E2E_USER"), Password: os.Getenv("DV_PG_E2E_PASSWORD"), DBName: os.Getenv("DV_PG_E2E_DB"),
		PingInterval: 10, MinConns: 1, MaxConns: 8,
	}, l)
	require.NoError(t, err)

	chain, url := newFakeChain(t)
	conf := &config.Config{Signer: config.Signer{
		Addr:     os.Getenv("DV_SIGNER_E2E_ADDR"),
		CertFile: os.Getenv("DV_SIGNER_E2E_CERT"), KeyFile: os.Getenv("DV_SIGNER_E2E_KEY"),
		ServerPin: os.Getenv("DV_SIGNER_E2E_PIN"), IdentityPublicKey: os.Getenv("DV_SIGNER_E2E_IDENTITY"),
		Timeout: 30 * time.Second,
	}}
	conf.Transfers.Enabled = true
	conf.Transfers.RefundCooldown = time.Hour
	conf.Transfers.RefundWithoutTOTP = true
	conf.Blockchain.TON.Enabled = true
	conf.ExplorerProxy.Addr = url

	sdk := walletsdk.New(walletsdk.Config{})
	st := store.New(psql)
	broker := dispatcher.New()
	go broker.CreatedHotWalletDispatcher().Start()
	explorer, err := eproxy.New(ctx, conf.ExplorerProxy, sdk.TON)
	require.NoError(t, err)
	bc, err := blockchains.New(ctx, conf.Blockchain, sdk)
	require.NoError(t, err)
	bs, err := baseservices.New(ctx, l, conf, st, explorer, bc, nil, broker, nil, sdk)
	require.NoError(t, err)

	e := &env{t: t, ctx: ctx, l: l, st: st, bs: bs, chain: chain}
	a, b := e.owner(), e.owner()

	cold := randomAddress()
	coldAddr, err := sdk.TON.NormalizeAddress(cold.RawString())
	require.NoError(t, err)
	external, err := sdk.TON.NormalizeAddress(randomAddress().RawString())
	require.NoError(t, err)
	// the owner gives the address in another form; the processing wallet is attested too
	require.NoError(t, bs.Wallets().Cold().BatchAttachColdWallets(ctx, a.id, []wallets.ColdWalletsOfBlockchain{{
		Blockchain: wconstants.BlockchainTypeTON, Addresses: []string{cold.RawString()},
	}}, e.code(a, 1)))
	e.chain.fund(a.processing, gram, 10_000_000_000)
	e.chain.fund(b.processing, gram, 10_000_000_000)

	t.Run("jetton to a cold wallet with a gas top-up", func(t *testing.T) {
		e := e.with(t)
		hot := e.hot(a)
		e.chain.fund(hot, usdt, 12_345_678)
		tr := e.create(transfers.CreateTransferRequest{OwnerID: a.id, FromAddresses: []string{hot}, ToAddresses: []string{cold.RawString()}, AssetIdentifier: usdt, WholeAmount: true})
		require.Equal(t, coldAddr, tr.GetToAddress(), "normalized")

		_, err := bs.Transfers().Create(ctx, transfers.CreateTransferRequest{
			OwnerID: a.id, RequestID: uuid.NewString(), Blockchain: wconstants.BlockchainTypeTON,
			FromAddresses: []string{raw(hot)}, ToAddresses: []string{coldAddr}, AssetIdentifier: usdt, WholeAmount: true,
		})
		require.ErrorIs(t, err, rpccode.GetErrorByCode(rpccode.RPCCodeAddressIsTaken))

		tr = e.run(tr, constants.TransferStatusCompleted)
		require.EqualValues(t, 12_345_678, e.chain.units(coldAddr, usdt))
		require.Zero(t, e.chain.units(hot, usdt))
		require.Equal(t, raw(a.processing), e.chain.response[raw(hot)], "the unspent GRAM returns to the processing wallet")
		// top-up 0.055 + 0.005, the jetton takes 0.05 + the fee
		require.EqualValues(t, 60_000_000-50_000_000-fakeFee, e.chain.units(hot, gram))

		txs := e.systemTxs(tr)
		require.Len(t, txs, 2)
		for _, tx := range txs {
			require.Equal(t, models.TransferTransactionsStatusConfirmed, tx.Status)
			require.Contains(t, e.chain.txs, tx.TxHash, "the hash of the crediting transaction")
			require.Equal(t, "0.0011", tx.NativeTokenFee.String())
		}
		require.Equal(t, raw(coldAddr), e.chain.txs[tr.TxHash.String].GetAddressTo())
	})

	t.Run("the scanner is ahead of the transfer", func(t *testing.T) {
		e := e.with(t)
		hot := e.hot(a)
		e.chain.fund(hot, usdt, 1_000_000)
		e.chain.fund(hot, gram, 100_000_000)
		tr := e.create(transfers.CreateTransferRequest{OwnerID: a.id, FromAddresses: []string{hot}, ToAddresses: []string{coldAddr}, AssetIdentifier: usdt, WholeAmount: true})

		// the scanner reports user-friendly addresses, see eproxy.normalizeTransactions
		scanned := func(from, to string) *transactionsv2.Event {
			asset := usdt
			return &transactionsv2.Event{AssetIdentifier: &asset, AddressFrom: &from, AddressTo: &to}
		}
		var pending, unrelated []bool
		e.chain.onInfo = func(tx *transactionsv2.Transaction) {
			ok, err := bs.Transfers().IsTONDeliveryPending(ctx, a.id, tx.GetHash(), scanned(hot, coldAddr))
			assert.NoError(t, err)
			pending = append(pending, ok)
			ok, err = bs.Transfers().IsTONDeliveryPending(ctx, a.id, tx.GetHash(), scanned(hot, external))
			assert.NoError(t, err)
			unrelated = append(unrelated, ok)
		}
		defer func() { e.chain.onInfo = nil }()
		tr = e.run(tr, constants.TransferStatusCompleted)

		require.GreaterOrEqual(t, len(pending), 2)
		require.True(t, pending[0], "the hash of the transaction is not saved yet")
		require.False(t, pending[len(pending)-1], "the transfer is found by the hash")
		require.NotContains(t, unrelated, true)

		var statuses, withPending int
		require.NoError(t, st.PSQLConn().QueryRow(ctx, `select count(*), count(*) filter (where payload -> 'system_transactions' @> '[{"status": "pending"}]')
			from webhooks where payload ->> 'request_id' = $1`, tr.RequestID).Scan(&statuses, &withPending))
		require.Positive(t, statuses)
		require.Zero(t, withPending, "the hash of a message is not reported")
	})

	t.Run("lost messages are sent again", func(t *testing.T) {
		e := e.with(t)
		hot := e.hot(a)
		e.chain.fund(hot, usdt, 1_000_000)
		sent := e.chain.sent
		e.chain.lose = 2 // both of the top-up
		tr := e.create(transfers.CreateTransferRequest{OwnerID: a.id, FromAddresses: []string{hot}, ToAddresses: []string{coldAddr}, AssetIdentifier: usdt, WholeAmount: true})
		before := e.chain.units(coldAddr, usdt)
		tr = e.run(tr, constants.TransferStatusCompleted)
		require.EqualValues(t, 1_000_000, e.chain.units(coldAddr, usdt)-before)
		require.Equal(t, 4, e.chain.sent-sent)
		require.Len(t, e.systemTxs(tr), 2, "lost messages are forgotten")
	})

	t.Run("a message that always expires fails the transfer", func(t *testing.T) {
		e := e.with(t)
		hot := e.hot(a)
		e.chain.fund(hot, gram, 1_000_000_000)
		e.chain.lose = maxAttempts
		tr := e.create(transfers.CreateTransferRequest{OwnerID: a.id, FromAddresses: []string{hot}, ToAddresses: []string{coldAddr}, AssetIdentifier: gram, WholeAmount: true})
		tr = e.run(tr, constants.TransferStatusFailed)
		require.Zero(t, e.chain.lose)
		require.False(t, tr.BroadcastAt.Valid)
		require.EqualValues(t, 1_000_000_000, e.chain.units(hot, gram))
	})

	t.Run("whole GRAM", func(t *testing.T) {
		e := e.with(t)
		hot := e.hot(a)
		e.chain.fund(hot, gram, 1_000_000_000)
		e.chain.lose = 1
		tr := e.create(transfers.CreateTransferRequest{OwnerID: a.id, FromAddresses: []string{hot}, ToAddresses: []string{coldAddr}, AssetIdentifier: gram, WholeAmount: true})
		tr = e.run(tr, constants.TransferStatusCompleted)
		require.EqualValues(t, 995_000_000, e.chain.units(coldAddr, gram))
		require.Len(t, e.systemTxs(tr), 1)
		require.Equal(t, "0.995", e.systemTxs(tr)[0].NativeTokenAmount.String())
	})

	t.Run("a refused jetton fails the transfer", func(t *testing.T) {
		e := e.with(t)
		hot := e.hot(a)
		e.chain.fund(hot, usdt, 1_000_000)
		e.chain.fund(hot, gram, 100_000_000)
		e.chain.failJetton = 1
		tr := e.create(transfers.CreateTransferRequest{OwnerID: a.id, FromAddresses: []string{hot}, ToAddresses: []string{coldAddr}, AssetIdentifier: usdt, WholeAmount: true})
		tr = e.run(tr, constants.TransferStatusFailed)
		require.Equal(t, models.TransferTransactionsStatusFailed, e.systemTxs(tr)[0].Status)
	})

	t.Run("a rejected message fails the transfer", func(t *testing.T) {
		e := e.with(t)
		hot := e.hot(a)
		e.chain.fund(hot, gram, 1_000_000_000)
		e.chain.reject = 1
		tr := e.create(transfers.CreateTransferRequest{OwnerID: a.id, FromAddresses: []string{hot}, ToAddresses: []string{coldAddr}, AssetIdentifier: gram, WholeAmount: true})
		tr = e.run(tr, constants.TransferStatusFailed)
		require.Empty(t, e.systemTxs(tr))
		require.False(t, tr.BroadcastAt.Valid)
	})

	t.Run("payouts of the processing wallet", func(t *testing.T) {
		e := e.with(t)
		e.chain.fund(b.processing, usdt, 5_000_000)
		for asset, amount := range map[string]string{gram: "1.5", usdt: "2.5"} {
			before := e.chain.units(external, asset)
			tr := e.create(transfers.CreateTransferRequest{OwnerID: b.id, FromAddresses: []string{b.processing}, ToAddresses: []string{external}, AssetIdentifier: asset, Amount: exact(amount)})
			e.run(tr, constants.TransferStatusCompleted)
			want := map[string]int64{gram: 1_500_000_000, usdt: 2_500_000}[asset]
			require.EqualValues(t, want, e.chain.units(external, asset)-before)
		}
	})

	t.Run("withdrawal with totp", func(t *testing.T) {
		e := e.with(t)
		hot := e.hot(b)
		e.chain.fund(hot, usdt, 3_000_000)
		before := e.chain.units(external, usdt)
		e.chain.fund(hot, gram, 200_000_000)
		e.chain.lose = 1 // the approval allows to sign the transfer again
		tr := e.create(transfers.CreateTransferRequest{
			OwnerID: b.id, FromAddresses: []string{hot}, ToAddresses: []string{external}, AssetIdentifier: usdt, Amount: exact("2"),
			Purpose: constants.TransferPurposeWithdrawal, TOTP: e.code(b, 1),
		})
		e.run(tr, constants.TransferStatusCompleted)
		require.EqualValues(t, 2_000_000, e.chain.units(external, usdt)-before)
	})

	t.Run("refund to the sender", func(t *testing.T) {
		e := e.with(t)
		hot, asset, value := e.hot(b), gram, "1"
		e.chain.fund(hot, gram, 1_000_000_000)
		source := fmt.Sprintf("%064x", 7)
		rawExternal, rawHot := raw(external), raw(hot)
		typ, status := transactionsv2.EventType_EVENT_TYPE_TRANSFER, transactionsv2.EventStatus_EVENT_STATUS_SUCCESS
		e.chain.txs[source] = &transactionsv2.Transaction{Hash: source, Confirmations: 5, AddressFrom: &rawExternal, Events: []*transactionsv2.Event{{
			Type: &typ, Status: &status, AssetIdentifier: &asset, AddressFrom: &rawExternal, AddressTo: &rawHot, Value: &value,
		}}}
		before := e.chain.units(external, gram)
		tr := e.create(transfers.CreateTransferRequest{
			OwnerID: b.id, FromAddresses: []string{hot}, ToAddresses: []string{external}, AssetIdentifier: gram, Amount: exact("1"),
			Purpose: constants.TransferPurposeRefund, SourceTxHash: &source,
		})
		e.run(tr, constants.TransferStatusCompleted)
		require.EqualValues(t, 995_000_000, e.chain.units(external, gram)-before)
	})

	t.Run("refused requests", func(t *testing.T) {
		hot := e.hot(a)
		e.chain.fund(hot, gram, 1_000_000_000)
		testnet := ton.Address{TestOnly: true, Hash: [32]byte{1}}.String()
		kind := "burntrx"
		for want, req := range map[string]transfers.CreateTransferRequest{
			"invalid address":          {ToAddresses: []string{testnet}, AssetIdentifier: gram, WholeAmount: true},
			"kind is not supported":    {ToAddresses: []string{coldAddr}, AssetIdentifier: gram, WholeAmount: true, Kind: &kind},
			"invalid asset identifier": {ToAddresses: []string{coldAddr}, AssetIdentifier: "USDT-TON", WholeAmount: true},
			"fee is exceeded":          {ToAddresses: []string{coldAddr}, AssetIdentifier: gram, WholeAmount: true, FeeMax: exact("0.001")},
			"required: 1.005":          {ToAddresses: []string{coldAddr}, AssetIdentifier: gram, Amount: exact("1")},
		} {
			req.OwnerID, req.RequestID, req.Blockchain, req.FromAddresses = a.id, uuid.NewString(), wconstants.BlockchainTypeTON, []string{hot}
			_, err := bs.Transfers().Create(ctx, req)
			require.ErrorContains(t, err, want)
		}
	})
}

func (e *env) with(t *testing.T) *env {
	t.Helper()
	c := *e
	c.t = t
	return &c
}

// randomAddress is new in every run: an address has one owner in the database.
func randomAddress() ton.Address { return ton.Address{Hash: sha256.Sum256([]byte(uuid.NewString()))} }

func exact(s string) decimal.NullDecimal {
	return decimal.NewNullDecimal(decimal.RequireFromString(s))
}

func (e *env) owner() owner {
	e.t.Helper()
	clientID := uuid.New()
	_, err := e.st.PSQLConn().Exec(e.ctx, `insert into clients (id, secret_key, callback_url) values ($1, 'x', 'http://x')`, clientID)
	require.NoError(e.t, err)
	entropy, err := bip39.NewEntropy(128)
	require.NoError(e.t, err)
	mnemonic, err := bip39.NewMnemonic(entropy)
	require.NoError(e.t, err)
	created, err := e.bs.Owners().Create(e.ctx, owners.CreateParams{ClientID: clientID, ExternalID: uuid.NewString(), Mnemonic: mnemonic})
	require.NoError(e.t, err)
	processing, err := e.bs.Wallets().Processing().GetByBlockchain(e.ctx, created.ID, wconstants.BlockchainTypeTON)
	require.NoError(e.t, err)

	sf, err := e.bs.Signer().SecondFactor(e.ctx, created.ID)
	require.NoError(e.t, err)
	secret, err := sf.Enroll(e.ctx, "e2e")
	require.NoError(e.t, err)
	res := owner{id: created.ID, secret: secret, processing: processing.Address}
	require.NoError(e.t, sf.Confirm(e.ctx, e.code(res, 0)))
	return res
}

// code is the TOTP code of the owner steps ahead: a code is accepted once.
func (e *env) code(o owner, steps int) string {
	e.t.Helper()
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(o.secret)
	require.NoError(e.t, err)
	mac := hmac.New(sha1.New, key)
	mac.Write(binary.BigEndian.AppendUint64(nil, uint64(time.Now().Unix()/30+int64(steps)))) //nolint:gosec // positive
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(sum[offset:])&0x7fffffff)%1_000_000)
}

func (e *env) hot(o owner) string {
	e.t.Helper()
	w, err := e.bs.Wallets().Hot().Create(e.ctx, wallets.CreateHotWalletParams{OwnerID: o.id, Blockchain: wconstants.BlockchainTypeTON, ExternalWalletID: uuid.NewString()})
	require.NoError(e.t, err)
	return w.Address
}

func (e *env) create(req transfers.CreateTransferRequest) *models.Transfer {
	e.t.Helper()
	req.RequestID, req.Blockchain = uuid.NewString(), wconstants.BlockchainTypeTON
	tr, err := e.bs.Transfers().Create(e.ctx, req)
	require.NoError(e.t, err)
	return tr
}

// run executes the transfer as the worker does. Every run starts from the database, as
// after a restart.
func (e *env) run(tr *models.Transfer, want constants.TransferStatus) *models.Transfer {
	e.t.Helper()
	for range 60 {
		current, err := e.bs.Transfers().GetByID(e.ctx, tr.ID)
		require.NoError(e.t, err)
		if current.Status == want {
			return current
		}
		require.NotContains(e.t, []constants.TransferStatus{constants.TransferStatusCompleted, constants.TransferStatusFailed}, current.Status)

		fsm, err := NewFSM(e.l, e.st, e.bs, current)
		require.NoError(e.t, err)
		fsm.node = e.chain
		if err := fsm.Run(e.ctx); err != nil {
			e.t.Logf("run: %v", err)
			var snooze *river.JobSnoozeError
			if want == constants.TransferStatusCompleted {
				require.ErrorAs(e.t, err, &snooze)
			}
		}
	}
	require.Fail(e.t, "the transfer is not finished")
	return nil
}

func (e *env) systemTxs(tr *models.Transfer) []*models.TransferTransaction {
	e.t.Helper()
	txs, err := e.st.TransferTransactions().GetByTransfer(e.ctx, tr.ID)
	require.NoError(e.t, err)
	return txs
}
