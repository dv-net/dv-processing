package fsmton

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	addressesv2 "github.com/dv-net/dv-proto/gen/go/eproxy/addresses/v2"
	"github.com/dv-net/dv-proto/gen/go/eproxy/addresses/v2/addressesv2connect"
	assetsv2 "github.com/dv-net/dv-proto/gen/go/eproxy/assets/v2"
	"github.com/dv-net/dv-proto/gen/go/eproxy/assets/v2/assetsv2connect"
	transactionsv2 "github.com/dv-net/dv-proto/gen/go/eproxy/transactions/v2"
	"github.com/dv-net/dv-proto/gen/go/eproxy/transactions/v2/transactionsv2connect"
	"github.com/xssnick/tonutils-go/address"
	"github.com/xssnick/tonutils-go/tlb"
	"github.com/xssnick/tonutils-go/tvm/cell"

	"github.com/dv-net/dv-processing/pkg/utils"
	"github.com/dv-net/dv-processing/pkg/walletsdk/ton"
)

const (
	gram = "gram"
	usdt = "0:b113a994b5024a16719f69139328eb759596c38a25f59028b146fecdc3621dfe"
	// what the fake network takes for a message of a wallet
	fakeFee = 1_000_000
)

// fakeChain executes the messages signed by dv-signer: it is both the node and the explorer.
type fakeChain struct {
	*ton.Node // LockSender

	addressesv2connect.UnimplementedAddressesServiceHandler
	assetsv2connect.UnimplementedAssetsServiceHandler
	transactionsv2connect.UnimplementedTransactionsServiceHandler

	mu       sync.Mutex
	balances map[string]*big.Int // raw address + asset
	seqno    map[string]uint32
	keys     map[string]ed25519.PublicKey
	owners   map[string]ton.Address // jetton wallet -> owner
	done     map[string]*ton.Delivery
	txs      map[string]*transactionsv2.Transaction // by message and transaction hash
	response map[string]string                      // where the last excess of a sender goes

	sent int
	// next messages are lost, rejected or fail in the jetton wallet
	lose, reject, failJetton int
	// onInfo is called when the explorer is asked for a transaction
	onInfo func(tx *transactionsv2.Transaction)
}

func newFakeChain(t *testing.T) (*fakeChain, string) {
	t.Helper()
	f := &fakeChain{
		Node: ton.NewNode(ton.NodeConfig{}), balances: map[string]*big.Int{}, seqno: map[string]uint32{}, keys: map[string]ed25519.PublicKey{},
		owners: map[string]ton.Address{}, done: map[string]*ton.Delivery{}, txs: map[string]*transactionsv2.Transaction{}, response: map[string]string{},
	}
	mux := http.NewServeMux()
	mux.Handle(addressesv2connect.NewAddressesServiceHandler(fakeAddresses{f}))
	mux.Handle(assetsv2connect.NewAssetsServiceHandler(fakeAssets{f}))
	mux.Handle(transactionsv2connect.NewTransactionsServiceHandler(f))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return f, srv.URL
}

func raw(s string) string {
	a, err := ton.ParseAddress(s)
	if err != nil {
		panic(err)
	}
	return a.RawString()
}

func (f *fakeChain) balance(addr, asset string) *big.Int {
	key := raw(addr) + asset
	if f.balances[key] == nil {
		f.balances[key] = new(big.Int)
	}
	return f.balances[key]
}

func (f *fakeChain) fund(addr, asset string, units int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.balance(addr, asset)
	b.Add(b, big.NewInt(units))
}

func (f *fakeChain) units(addr, asset string) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.balance(addr, asset).Int64()
}

// node

func (f *fakeChain) Account(_ context.Context, wallet ton.Address) (*ton.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := wallet.RawString()
	return &ton.Account{Balance: new(big.Int).Set(f.balance(key, gram)), Seqno: f.seqno[key], PublicKey: f.keys[key]}, nil
}

func std(a ton.Address) *address.Address { return address.NewAddress(0, byte(a.Workchain), a.Hash[:]) } //nolint:gosec // test

// JettonWallet computes the USDT wallet: dv-signer checks it.
func (f *fakeChain) JettonWallet(_ context.Context, master, owner ton.Address) (ton.Address, error) {
	codeHash, err := hex.DecodeString("8f452d7a4dfd74066b682365177259ed05734435be76b5fd4bd5d8af2b7c3d68")
	if err != nil {
		return ton.Address{}, err
	}
	code, err := cell.BeginCell().MustStoreUInt(2, 8).MustStoreSlice(codeHash, 256).EndCellSpecial(true)
	if err != nil {
		return ton.Address{}, err
	}
	data := cell.BeginCell().MustStoreUInt(0, 8).MustStoreAddr(std(owner)).MustStoreAddr(std(master)).EndCell()
	var res ton.Address
	copy(res.Hash[:], cell.BeginCell().MustStoreUInt(0b00110, 5).MustStoreRef(code).MustStoreRef(data).EndCell().Hash())
	f.mu.Lock()
	defer f.mu.Unlock()
	f.owners[res.RawString()] = owner
	return res, nil
}

func (f *fakeChain) Send(_ context.Context, message []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent++

	root, err := cell.FromBOC(message)
	if err != nil {
		return err
	}
	var ext tlb.ExternalMessage
	if err := tlb.Parse(&ext, root); err != nil {
		return err
	}
	hash := hex.EncodeToString(ext.NormalizedHash())
	switch {
	case f.reject > 0:
		f.reject--
		return ton.ErrRejected
	case f.lose > 0:
		f.lose--
		f.done[hash] = &ton.Delivery{Status: ton.DeliveryExpired}
		return errors.New("timeout")
	}

	wallet := ext.DstAddr.StringRaw()
	if (ext.StateInit != nil) != (f.seqno[wallet] == 0) {
		return fmt.Errorf("unexpected state init of %s", wallet)
	}
	if ext.StateInit != nil {
		s := ext.StateInit.Data.MustBeginParse()
		s.MustLoadSlice(1 + 32 + 32)
		f.keys[wallet] = s.MustLoadSlice(256)
	}
	s := ext.Body.MustBeginParse()
	s.MustLoadSlice(32 + 32 + 32)
	if seqno := uint32(s.MustLoadUInt(32)); seqno != f.seqno[wallet] { //nolint:gosec // 32 bits
		return fmt.Errorf("%w: seqno %d", ton.ErrRejected, seqno)
	}
	f.seqno[wallet]++

	actions := s.MustLoadRef()
	actions.MustLoadRef()
	msg, err := actions.LoadRefCell()
	if err != nil {
		return err
	}
	var in tlb.InternalMessage
	if err := tlb.Parse(&in, msg); err != nil {
		return err
	}
	return f.execute(hash, wallet, &in)
}

func (f *fakeChain) execute(hash, wallet string, in *tlb.InternalMessage) error {
	take := func(asset string, amount *big.Int) error {
		b := f.balance(wallet, asset)
		if b.Cmp(amount) < 0 {
			return fmt.Errorf("%s has %s of %s, needs %s", wallet, b, asset, amount)
		}
		b.Sub(b, amount)
		return nil
	}
	if err := take(gram, new(big.Int).Add(in.Amount.Nano(), big.NewInt(fakeFee))); err != nil {
		return err
	}

	asset, to, amount := gram, in.DstAddr.StringRaw(), in.Amount.Nano()
	if in.Bounce {
		body := in.Body.MustBeginParse()
		body.MustLoadSlice(32 + 64)
		asset, amount = usdt, body.MustLoadBigCoins()
		to = body.MustLoadAddr().StringRaw()
		f.response[wallet] = body.MustLoadAddr().StringRaw()
		if owner := f.owners[in.DstAddr.StringRaw()]; owner.RawString() != wallet {
			return errors.New("not the jetton wallet of the sender")
		}
		if f.failJetton > 0 {
			f.failJetton--
			f.done[hash] = &ton.Delivery{Status: ton.DeliveryFailed, Fee: big.NewInt(fakeFee), Reason: "the jetton wallet has not sent the jetton"}
			return nil
		}
		if err := take(usdt, amount); err != nil {
			return err
		}
	}
	b := f.balance(to, asset)
	b.Add(b, amount)

	msgHash, txHash := sha256.Sum256([]byte("msg"+hash)), sha256.Sum256([]byte("tx"+hash))
	decimals := int32(ton.AssetDecimals)
	if asset == usdt {
		decimals = 6
	}
	tx := &transactionsv2.Transaction{
		Hash: hex.EncodeToString(txHash[:]), Confirmations: 1, Fee: "0.0001", AddressFrom: &wallet, AddressTo: &to,
		Events: []*transactionsv2.Event{{
			Type: utils.Pointer(transactionsv2.EventType_EVENT_TYPE_TRANSFER), Status: utils.Pointer(transactionsv2.EventStatus_EVENT_STATUS_SUCCESS),
			AssetIdentifier: &asset, AddressFrom: &wallet, AddressTo: &to, Value: utils.Pointer(fromUnits(amount, decimals)),
		}},
	}
	f.txs[hex.EncodeToString(msgHash[:])], f.txs[tx.Hash] = tx, tx
	f.done[hash] = &ton.Delivery{Status: ton.DeliverySent, Fee: big.NewInt(fakeFee), MessageHash: hex.EncodeToString(msgHash[:])}
	return nil
}

func (f *fakeChain) Delivery(_ context.Context, m ton.SentMessage) (*ton.Delivery, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d := f.done[m.Hash]; d != nil {
		if d.Status == ton.DeliveryExpired {
			// valid_until has passed: the wallet is not waited for any more
			sender := f.LockSender(m.Wallet)
			defer sender.Unlock()
			sender.Sent(0, time.Time{})
		}
		return d, nil
	}
	return &ton.Delivery{Status: ton.DeliveryPending}, nil
}

// explorer

type fakeAddresses struct{ *fakeChain }

func (f fakeAddresses) Balance(_ context.Context, r *connect.Request[addressesv2.BalanceRequest]) (*connect.Response[addressesv2.BalanceResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	decimals := int32(ton.AssetDecimals)
	if r.Msg.GetAssetIdentifier() == usdt {
		decimals = 6
	}
	return connect.NewResponse(&addressesv2.BalanceResponse{Amount: fromUnits(f.balance(r.Msg.GetAddress(), r.Msg.GetAssetIdentifier()), decimals)}), nil
}

func (f fakeAddresses) Info(context.Context, *connect.Request[addressesv2.InfoRequest]) (*connect.Response[addressesv2.InfoResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, nil)
}

type fakeAssets struct{ *fakeChain }

func (f fakeAssets) Info(_ context.Context, r *connect.Request[assetsv2.InfoRequest]) (*connect.Response[assetsv2.InfoResponse], error) {
	decimals := uint32(ton.AssetDecimals)
	if r.Msg.GetIdentifier() == usdt {
		decimals = 6
	}
	return connect.NewResponse(&assetsv2.InfoResponse{Decimals: &decimals}), nil
}

func (f *fakeChain) GetInfo(_ context.Context, r *connect.Request[transactionsv2.GetInfoRequest]) (*connect.Response[transactionsv2.GetInfoResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	tx := f.txs[r.Msg.GetHash()]
	if tx == nil {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("transaction not found"))
	}
	if f.onInfo != nil {
		f.onInfo(tx)
	}
	return connect.NewResponse(&transactionsv2.GetInfoResponse{Transaction: tx}), nil
}
