package ton

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/xssnick/tonutils-go/tlb"
	"github.com/xssnick/tonutils-go/tvm/cell"
)

func init() { apiRetryDelay = time.Millisecond }

type fakeTx struct {
	lt     uint64
	cell   *cell.Cell
	pruned bool // the node has deleted it
}

// fakeAPI is TON HTTP API v2 with the transactions of accounts, the oldest first.
type fakeAPI struct {
	t     *testing.T
	now   time.Time
	seqno map[string]uint32 // of deployed wallets
	txs   map[string][]fakeTx
}

func (f *fakeAPI) node() *Node {
	srv := httptest.NewServer(f)
	f.t.Cleanup(srv.Close)
	return NewNode(NodeConfig{Address: srv.URL + "/"})
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	account := r.URL.Query().Get("address")
	switch r.Method + " " + r.URL.Path {
	case "GET /getAddressInformation":
		res := map[string]any{"balance": 0, "data": "", "state": "uninitialized", "sync_utime": f.now.Unix()}
		last := map[string]any{"lt": "0", "hash": make([]byte, 32)}
		if txs := f.txs[account]; len(txs) > 0 {
			tx := txs[len(txs)-1]
			last = map[string]any{"lt": strconv.FormatUint(tx.lt, 10), "hash": tx.cell.Hash()}
		}
		if seqno, ok := f.seqno[account]; ok {
			data := cell.BeginCell().MustStoreUInt(1, 1).MustStoreUInt(uint64(seqno), 32).MustStoreUInt(0, 32).
				MustStoreSlice(make([]byte, 32), 256).MustStoreUInt(0, 1).EndCell()
			res["state"], res["data"], res["balance"] = "active", data.ToBOC(), "123"
		}
		res["last_transaction_id"] = last
		apiReply(w, http.StatusOK, res)
	case "GET /getTransactions":
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		txs := f.txs[account]
		i := len(txs) - 1
		for i >= 0 && (strconv.FormatUint(txs[i].lt, 10) != r.URL.Query().Get("lt") || hex.EncodeToString(txs[i].cell.Hash()) != r.URL.Query().Get("hash")) {
			i--
		}
		res := []any{}
		for ; i >= 0 && len(res) < limit; i-- {
			if txs[i].pruned {
				apiReply(w, http.StatusInternalServerError, "LITE_SERVER_UNKNOWN: cannot find block: lt not in db")
				return
			}
			res = append(res, map[string]any{"data": txs[i].cell.ToBOC()})
		}
		apiReply(w, http.StatusOK, res)
	default:
		apiReply(w, http.StatusNotFound, "method not allowed")
	}
}

func apiReply(w http.ResponseWriter, status int, v any) {
	w.WriteHeader(status)
	res := map[string]any{"ok": status == http.StatusOK, "result": v}
	if status != http.StatusOK {
		res = map[string]any{"ok": false, "error": v, "code": status}
	}
	_ = json.NewEncoder(w).Encode(res)
}

func (f *fakeAPI) add(account Address, in any, at time.Time, lt uint64, out ...*tlb.InternalMessage) {
	f.t.Helper()
	key := account.RawString()
	tx := &tlb.Transaction{
		AccountAddr: account.Hash[:], LT: lt, Now: uint32(at.Unix()), PrevTxHash: make([]byte, 32), //nolint:gosec // test values
		OutMsgCount: uint16(len(out)), OrigStatus: tlb.AccountStatusActive, EndStatus: tlb.AccountStatusActive, //nolint:gosec // test values
		StateUpdate: tlb.HashUpdate{OldHash: make([]byte, 32), NewHash: make([]byte, 32)},
		Description: tlb.TransactionDescriptionStorage{StoragePhase: tlb.StoragePhase{StatusChange: tlb.AccStatusChange{Type: tlb.AccStatusChangeUnchanged}}},
	}
	if n := len(f.txs[key]); n > 0 {
		last := f.txs[key][n-1]
		tx.PrevTxLT, tx.PrevTxHash = last.lt, last.cell.Hash()
	}
	tx.TotalFees.Coins = tlb.FromNanoTON(big.NewInt(1000))
	tx.IO.In = &tlb.Message{Msg: in.(tlb.AnyMessage)}
	if len(out) > 0 {
		dict := cell.NewDict(15)
		for i, msg := range out {
			c, err := tlb.ToCell(msg)
			require.NoError(f.t, err)
			require.NoError(f.t, dict.SetIntKey(big.NewInt(int64(i)), cell.BeginCell().MustStoreRef(c).EndCell()))
		}
		tx.IO.Out = &tlb.MessagesList{List: dict}
	}
	c, err := tlb.ToCell(tx)
	require.NoError(f.t, err)
	f.txs[key] = append(f.txs[key], fakeTx{lt: lt, cell: c})
}

func (f *fakeAPI) prune(account Address) {
	txs := f.txs[account.RawString()]
	for i := range txs {
		txs[i].pruned = true
	}
}

func internal(from, to Address, lt uint64, op uint64, bounced bool) *tlb.InternalMessage {
	return &tlb.InternalMessage{
		IHRDisabled: true, Bounced: bounced, SrcAddr: from.std(), DstAddr: to.std(), Amount: tlb.FromNanoTON(big.NewInt(1)),
		FwdFee: tlb.FromNanoTON(big.NewInt(10)), CreatedLT: lt, Body: cell.BeginCell().MustStoreUInt(op, 32).EndCell(),
	}
}

func TestDelivery(t *testing.T) {
	wallet, jetton, dest := Address{Hash: [32]byte{1}}, Address{Hash: [32]byte{2}}, Address{Hash: [32]byte{3}}
	sentAt := time.Unix(1_700_000_000, 0)
	until := sentAt.Add(MessageTTL)
	ext := func(seqno uint64) *tlb.ExternalMessage {
		return &tlb.ExternalMessage{DstAddr: wallet.std(), Body: cell.BeginCell().MustStoreUInt(seqno, 32).EndCell()}
	}
	hash := hex.EncodeToString(ext(7).NormalizedHash())
	bounced := internal(jetton, wallet, 21, 0xffffffff, true)
	credit := internal(jetton, dest, 21, opInternalTransfer, false)
	creditCell, err := tlb.ToCell(credit)
	require.NoError(t, err)
	native := internal(wallet, dest, 11, 0, false)
	nativeCell, err := tlb.ToCell(native)
	require.NoError(t, err)

	tests := map[string]struct {
		chain  func(f *fakeAPI)
		native bool
		now    time.Time
		seqno  uint32 // of the wallet; the message has 7
		status DeliveryStatus
		hash   string
		fee    int64
		err    bool
	}{
		"not executed yet":    {status: DeliveryPending, now: until},
		"may still be landed": {status: DeliveryPending, now: until.Add(expiryMargin)},
		"expired":             {status: DeliveryExpired, now: until.Add(expiryMargin + time.Second)},
		"not executed, the history is deleted": {
			chain: func(f *fakeAPI) {
				f.add(wallet, ext(6), sentAt.Add(-48*time.Hour), 10, native)
				f.prune(wallet)
			},
			status: DeliveryPending, now: until,
		},
		"expired, the history is deleted": {
			chain: func(f *fakeAPI) {
				f.add(wallet, ext(6), sentAt.Add(-48*time.Hour), 10, native)
				f.prune(wallet)
			},
			status: DeliveryExpired, now: until.Add(time.Hour),
		},
		"executed, but the history is deleted": {
			seqno: 8, chain: func(f *fakeAPI) {
				f.add(wallet, ext(7), sentAt, 10, native)
				f.prune(wallet)
			},
			err: true, now: until.Add(48 * time.Hour),
		},
		"another message took the seqno": {
			seqno: 8, chain: func(f *fakeAPI) {
				f.add(wallet, ext(5), sentAt.Add(-time.Hour), 9, native)
				f.add(wallet, ext(6), sentAt, 10, native)
			},
			status: DeliveryExpired, now: until.Add(time.Hour),
		},
		"native, older history is deleted": {
			seqno: 8, native: true, chain: func(f *fakeAPI) {
				f.add(wallet, ext(6), sentAt.Add(-48*time.Hour), 5, native)
				f.prune(wallet)
				f.add(wallet, ext(7), sentAt, 10, native)
			},
			status: DeliverySent, hash: hex.EncodeToString(nativeCell.Hash()), fee: 1010,
		},
		"jetton wallet has not run, its history is deleted": {
			seqno: 8, chain: func(f *fakeAPI) {
				f.add(jetton, internal(dest, jetton, 5, 0, false), sentAt.Add(-48*time.Hour), 6)
				f.prune(jetton)
				f.add(wallet, ext(7), sentAt, 10, internal(wallet, jetton, 11, opJettonTransfer, false))
			},
			status: DeliveryPending, now: until.Add(time.Hour),
		},
		"expired, another message is executed": {
			seqno: 7, chain: func(f *fakeAPI) { f.add(wallet, ext(6), sentAt, 10, native) },
			status: DeliveryExpired, now: until.Add(time.Hour),
		},
		"native": {
			seqno: 8, native: true, chain: func(f *fakeAPI) { f.add(wallet, ext(7), sentAt, 10, native) },
			status: DeliverySent, hash: hex.EncodeToString(nativeCell.Hash()), fee: 1010,
		},
		"nothing is sent": {
			seqno: 8, native: true, chain: func(f *fakeAPI) { f.add(wallet, ext(7), sentAt, 10) },
			status: DeliveryFailed, fee: 1000,
		},
		"on another page": {
			seqno: 8, native: true, chain: func(f *fakeAPI) {
				f.add(wallet, ext(7), sentAt, 10, native)
				for i := range uint64(40) {
					f.add(wallet, internal(dest, wallet, 100+i, 0, false), sentAt, 100+i)
				}
			},
			status: DeliverySent, hash: hex.EncodeToString(nativeCell.Hash()), fee: 1010,
		},
		"jetton wallet has not run": {
			seqno: 8, chain: func(f *fakeAPI) {
				f.add(wallet, ext(7), sentAt, 10, internal(wallet, jetton, 11, opJettonTransfer, false))
			},
			status: DeliveryPending, now: until.Add(time.Hour),
		},
		"jetton": {
			seqno: 8, chain: func(f *fakeAPI) {
				f.add(jetton, internal(dest, jetton, 5, 0, false), sentAt, 6)
				f.add(wallet, ext(7), sentAt, 10, internal(wallet, jetton, 11, opJettonTransfer, false))
				f.add(jetton, internal(wallet, jetton, 11, opJettonTransfer, false), sentAt, 20, credit)
				f.add(jetton, internal(dest, jetton, 29, 0, false), sentAt, 30)
			},
			status: DeliverySent, hash: hex.EncodeToString(creditCell.Hash()), fee: 2020,
		},
		"jetton is not enough": {
			seqno: 8, chain: func(f *fakeAPI) {
				f.add(wallet, ext(7), sentAt, 10, internal(wallet, jetton, 11, opJettonTransfer, false))
				f.add(jetton, internal(wallet, jetton, 11, opJettonTransfer, false), sentAt, 20, bounced)
			},
			status: DeliveryFailed, fee: 2010,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			seqno := max(tt.seqno, 7)
			api := &fakeAPI{t: t, now: tt.now, seqno: map[string]uint32{wallet.RawString(): seqno}, txs: map[string][]fakeTx{}}
			if api.now.IsZero() {
				api.now = sentAt
			}
			if tt.chain != nil {
				tt.chain(api)
			}

			m := SentMessage{Wallet: wallet, Hash: hash, Seqno: 7, ValidUntil: until}
			if !tt.native {
				m.JettonWallet = &jetton
			}
			d, err := api.node().Delivery(t.Context(), m)
			if tt.err {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.status, d.Status, d.Reason)
			require.Equal(t, tt.hash, d.MessageHash)
			if tt.fee > 0 {
				require.Equal(t, tt.fee, d.Fee.Int64())
			}
			require.Equal(t, tt.status == DeliveryFailed, d.Reason != "")
		})
	}
}

func TestAccount(t *testing.T) {
	wallet := Address{Hash: [32]byte{1}}
	api := &fakeAPI{t: t, now: time.Now(), seqno: map[string]uint32{wallet.RawString(): 5}}
	acc, err := api.node().Account(t.Context(), wallet)
	require.NoError(t, err)
	require.Equal(t, uint32(5), acc.Seqno)
	require.Equal(t, int64(123), acc.Balance.Int64())
	require.Len(t, acc.PublicKey, 32)

	acc, err = api.node().Account(t.Context(), Address{})
	require.NoError(t, err)
	require.Zero(t, acc.Balance.Sign())
	require.Nil(t, acc.PublicKey)
}

func TestSendResult(t *testing.T) {
	const refusal = "LITE_SERVER_UNKNOWN: cannot apply external message to current state : not accepted"
	tests := map[string]struct {
		replies  []int // the status of every attempt, 0 drops the connection
		ok       bool
		rejected bool
		requests int32
	}{
		"accepted":             {replies: []int{200}, ok: true, requests: 1},
		"limited":              {replies: []int{429, 429, 429}, rejected: true, requests: 3},
		"limited, accepted":    {replies: []int{429, 200}, ok: true, requests: 2},
		"limited, unknown":     {replies: []int{429, 504}, requests: 2},
		"method is closed":     {replies: []int{404}, rejected: true, requests: 1},
		"refused by a node":    {replies: []int{500}, requests: 1},
		"liteserver timeout":   {replies: []int{504}, requests: 1},
		"gateway error":        {replies: []int{502}, requests: 1},
		"no working nodes":     {replies: []int{503}, requests: 1},
		"redirect":             {replies: []int{307}, requests: 1},
		"connection is broken": {replies: []int{0}, requests: 1},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				status := tt.replies[min(int(requests.Add(1)), len(tt.replies))-1]
				body, _ := io.ReadAll(r.Body)
				if r.URL.Path != "/sendBoc" || string(body) != fmt.Sprintf(`{"boc":%q}`, base64.StdEncoding.EncodeToString([]byte{1, 2})) || r.Header.Get("X-Test") != "1" {
					t.Errorf("unexpected request %s %s", r.URL, body)
				}
				switch status {
				case 0:
					panic(http.ErrAbortHandler)
				case http.StatusTemporaryRedirect:
					w.Header().Set("Location", "/sendBoc")
				}
				apiReply(w, status, refusal)
			}))
			defer srv.Close()

			err := NewNode(NodeConfig{Address: srv.URL, Headers: http.Header{"X-Test": {"1"}}}).Send(t.Context(), []byte{1, 2})
			require.Equal(t, tt.requests, requests.Load())
			if tt.ok {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.Equal(t, tt.rejected, errors.Is(err, ErrRejected), err)
		})
	}

	t.Run("no connection", func(t *testing.T) {
		srv := httptest.NewServer(nil)
		srv.Close()
		require.ErrorIs(t, NewNode(NodeConfig{Address: srv.URL}).Send(t.Context(), []byte{1}), ErrRejected)
	})
	t.Run("no answer", func(t *testing.T) {
		stop := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-stop }))
		defer srv.Close()
		defer close(stop)
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		err := NewNode(NodeConfig{Address: srv.URL}).Send(ctx, []byte{1})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.NotErrorIs(t, err, ErrRejected)
	})
}

func TestSenderBusy(t *testing.T) {
	node := NewNode(NodeConfig{})
	s := node.LockSender(Address{Hash: [32]byte{1}})
	require.False(t, s.Busy(0))
	s.Sent(5, time.Now().Add(time.Minute))
	s.Unlock()

	s = node.LockSender(Address{Hash: [32]byte{1}})
	defer s.Unlock()
	require.True(t, s.Busy(5))
	require.False(t, s.Busy(6), "executed")
	s.Sent(5, time.Now().Add(-time.Second))
	require.False(t, s.Busy(5), "expired")

	other := node.LockSender(Address{Hash: [32]byte{2}})
	defer other.Unlock()
	require.False(t, other.Busy(5))
}
