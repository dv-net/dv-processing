package ton

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/xssnick/tonutils-go/tlb"
	"github.com/xssnick/tonutils-go/tvm/cell"
)

const (
	// MessageTTL is how long a signed message may be executed. dv-signer signs up to 15 minutes.
	MessageTTL = 3 * time.Minute
	// expiryMargin covers shard blocks which are committed to the masterchain later than
	// they are made.
	expiryMargin = time.Minute

	// pages of transactions looked through in search of the one that got a message
	historyPageSize = 10
	historyMaxPages = 100
)

var (
	// ErrRejected: the message has not reached the node, it is not in the network.
	ErrRejected = errors.New("message is not accepted by the node")
	// ErrWalletBusy: the previous message of the wallet is not executed yet. A wallet
	// executes one message per seqno.
	ErrWalletBusy = errors.New("the previous message of the wallet is not executed yet")
)

// NodeConfig is a TON HTTP API v2 (ton-http-api) to connect to.
type NodeConfig struct {
	// Address is the base url: methods are its subpaths.
	Address string
	// Headers are added to every request.
	Headers http.Header
}

// Node is a client of a TON node through TON HTTP API v2. It uses only
// getAddressInformation, getTransactions, runGetMethod and sendBoc: a public node may
// refuse the rest.
type Node struct {
	api *httpAPI

	sendersMu sync.Mutex
	senders   map[string]*Sender
}

func NewNode(conf NodeConfig) *Node {
	return &Node{api: newHTTPAPI(conf), senders: make(map[string]*Sender)}
}

// accountState is the state of an account at the last block the node has applied.
type accountState struct {
	balance *big.Int
	status  string
	data    string
	// the last transaction, lastLT is 0 if there is none
	lastLT   uint64
	lastHash []byte
	// at is the time of the block
	at time.Time
}

const (
	paramAddress = "address"

	stateActive        = "active"
	stateUninitialized = "uninitialized"
)

func (n *Node) accountState(ctx context.Context, account Address) (*accountState, error) {
	var res struct {
		Balance           json.Number `json:"balance"` // a string, but the number 0 for an empty account
		Data              string      `json:"data"`
		State             string      `json:"state"`
		LastTransactionID struct {
			LT   uint64 `json:"lt,string"`
			Hash []byte `json:"hash"`
		} `json:"last_transaction_id"`
		SyncUtime int64 `json:"sync_utime"`
	}
	if err := n.api.get(ctx, "getAddressInformation", url.Values{paramAddress: {account.RawString()}}, apiAttempts, &res); err != nil {
		return nil, fmt.Errorf("get account %s: %w", account, err)
	}
	balance, ok := new(big.Int).SetString(res.Balance.String(), 10)
	if !ok || res.SyncUtime <= 0 || res.State == "" {
		return nil, fmt.Errorf("get account %s: unexpected response", account)
	}
	if balance.Sign() < 0 { // the api shows an account that has never existed so
		balance.SetInt64(0)
	}
	return &accountState{
		balance: balance, status: res.State, data: res.Data,
		lastLT: res.LastTransactionID.LT, lastHash: res.LastTransactionID.Hash, at: time.Unix(res.SyncUtime, 0),
	}, nil
}

// wallet reads the state of a wallet v5r1.
func (s *accountState) wallet() (*Account, error) {
	res := &Account{Balance: s.balance}
	switch s.status {
	case stateUninitialized:
		return res, nil
	case stateActive:
		data, err := parseBOC(s.data)
		if err != nil {
			return nil, fmt.Errorf("wallet data: %w", err)
		}
		if res.Seqno, res.PublicKey, err = walletData(data); err != nil {
			return nil, err
		}
		return res, nil
	default:
		return nil, fmt.Errorf("the account is %s", s.status)
	}
}

func parseBOC(s string) (*cell.Cell, error) {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, err
	}
	return cell.FromBOC(b)
}

// Account is the state of a wallet v5r1.
type Account struct {
	// Balance in nanograms.
	Balance *big.Int
	// Seqno of the next message.
	Seqno uint32
	// PublicKey of the wallet, nil if it is not deployed.
	PublicKey ed25519.PublicKey
}

// Account returns the state of a wallet v5r1.
func (n *Node) Account(ctx context.Context, wallet Address) (*Account, error) {
	state, err := n.accountState(ctx, wallet)
	if err != nil {
		return nil, err
	}
	acc, err := state.wallet()
	if err != nil {
		return nil, fmt.Errorf("account %s: %w", wallet, err)
	}
	return acc, nil
}

// JettonWallet returns the address of the owner's wallet of a jetton.
func (n *Node) JettonWallet(ctx context.Context, master, owner Address) (Address, error) {
	wallet, err := n.jettonWallet(ctx, master, owner)
	if err != nil {
		return Address{}, fmt.Errorf("get jetton wallet of %s: %w", owner, err)
	}
	return wallet, nil
}

func (n *Node) jettonWallet(ctx context.Context, master, owner Address) (Address, error) {
	arg := cell.BeginCell().MustStoreAddr(owner.std()).EndCell()

	var res struct {
		ExitCode *int                `json:"exit_code"`
		Stack    [][]json.RawMessage `json:"stack"`
	}
	if err := n.api.post(ctx, "runGetMethod", map[string]any{
		paramAddress: master.RawString(),
		"method":     "get_wallet_address",
		"stack":      [][]string{{"tvm.Slice", base64.StdEncoding.EncodeToString(arg.ToBOC())}},
	}, &res); err != nil {
		return Address{}, err
	}
	if res.ExitCode == nil || *res.ExitCode != 0 || len(res.Stack) != 1 || len(res.Stack[0]) != 2 {
		return Address{}, errors.New("get_wallet_address has failed")
	}

	var value struct {
		Bytes string `json:"bytes"`
	}
	if err := json.Unmarshal(res.Stack[0][1], &value); err != nil {
		return Address{}, fmt.Errorf("decode the result: %w", err)
	}
	c, err := parseBOC(value.Bytes)
	if err != nil {
		return Address{}, fmt.Errorf("decode the result: %w", err)
	}
	s, err := c.BeginParse()
	if err != nil {
		return Address{}, fmt.Errorf("decode the result: %w", err)
	}
	addr, err := s.LoadAddr()
	if err != nil {
		return Address{}, fmt.Errorf("decode the result: %w", err)
	}
	wallet, ok := fromStd(addr)
	if !ok {
		return Address{}, errors.New("not a standard address")
	}
	return wallet, nil
}

// Send sends a signed external message. On ErrRejected the message is not in the network;
// after any other error it may be.
func (n *Node) Send(ctx context.Context, message []byte) error {
	if err := n.api.send(ctx, message); err != nil {
		return fmt.Errorf("send message: %w", err)
	}
	return nil
}

// Sender serializes the messages of a wallet: transfers of different owners' hot wallets
// run at the same time, but the processing wallet that tops them up is one.
type Sender struct {
	mu    sync.Mutex
	seqno uint32
	until time.Time
}

// LockSender locks the wallet until Unlock.
func (n *Node) LockSender(wallet Address) *Sender {
	n.sendersMu.Lock()
	s, ok := n.senders[wallet.RawString()]
	if !ok {
		s = new(Sender)
		n.senders[wallet.RawString()] = s
	}
	n.sendersMu.Unlock()

	s.mu.Lock()
	return s
}

func (s *Sender) Unlock() { s.mu.Unlock() }

// Busy tells whether a message with this seqno has been sent and may still be executed.
func (s *Sender) Busy(seqno uint32) bool { return s.seqno == seqno && time.Now().Before(s.until) }

// Sent remembers the message sent with seqno.
func (s *Sender) Sent(seqno uint32, validUntil time.Time) { s.seqno, s.until = seqno, validUntil }

// Delivery is how far a sent message has got.
type Delivery struct {
	Status DeliveryStatus
	// MessageHash (hex) of the message that credits the recipient, when it is sent.
	MessageHash string
	// Fee in nanograms spent before that message.
	Fee *big.Int
	// Reason of DeliveryFailed.
	Reason string
}

type DeliveryStatus int

const (
	// DeliveryPending: not executed yet.
	DeliveryPending DeliveryStatus = iota
	// DeliveryExpired: not executed and never will be, the transfer may be sent again.
	DeliveryExpired
	// DeliveryFailed: executed, but the value was not sent.
	DeliveryFailed
	// DeliverySent: the value is on the way to the recipient in MessageHash.
	DeliverySent
)

// SentMessage identifies a message to follow.
type SentMessage struct {
	Wallet Address
	// Hash is the normalized hash of the external message.
	Hash       string
	Seqno      uint32
	ValidUntil time.Time
	// JettonWallet the message sends a jetton through; nil for GRAM.
	JettonWallet *Address
}

// Delivery follows a message from the wallet to the message that credits the recipient.
//
// In TON a transaction of the wallet proves only that the wallet has sent a message: the
// jetton wallets run in later transactions and may fail.
func (n *Node) Delivery(ctx context.Context, m SentMessage) (*Delivery, error) {
	hash, err := hex.DecodeString(m.Hash)
	if err != nil {
		return nil, fmt.Errorf("message hash: %w", err)
	}

	state, err := n.accountState(ctx, m.Wallet)
	if err != nil {
		return nil, fmt.Errorf("follow message %s: %w", m.Hash, err)
	}
	wallet, err := state.wallet()
	if err != nil {
		return nil, fmt.Errorf("follow message %s: account %s: %w", m.Hash, m.Wallet, err)
	}

	// the wallet moves to the next seqno when it executes a message: until then there is
	// nothing to look for, and the history before may be already deleted by the node
	var tx *tlb.Transaction
	if wallet.Seqno > m.Seqno {
		since := uint32(m.ValidUntil.Add(-MessageTTL - 10*time.Minute).Unix()) //nolint:gosec // positive
		if tx, err = n.findTransaction(ctx, m.Wallet, state,
			func(tx *tlb.Transaction) bool { return tx.Now < since },
			func(tx *tlb.Transaction) bool { return isExternal(tx, hash) }); err != nil {
			return nil, fmt.Errorf("follow message %s: %w", m.Hash, err)
		}
	}
	if tx == nil {
		// a message missing in the state of a block made after its expiration can not
		// appear later. The clock of this host proves nothing
		if state.at.After(m.ValidUntil.Add(expiryMargin)) {
			return &Delivery{Status: DeliveryExpired}, nil
		}
		return &Delivery{Status: DeliveryPending}, nil
	}

	out, err := sentMessage(tx, nil)
	if err != nil {
		return nil, fmt.Errorf("transaction %x: %w", tx.Hash, err)
	}
	res := &Delivery{Fee: tx.TotalFees.Coins.Nano()}
	if out == nil {
		res.Status, res.Reason = DeliveryFailed, fmt.Sprintf("transaction %x of the wallet has sent nothing", tx.Hash)
		return res, nil
	}
	res.Fee.Add(res.Fee, out.fwdFee)
	if m.JettonWallet == nil {
		res.Status, res.MessageHash = DeliverySent, out.hash
		return res, nil
	}

	jettonState, err := n.accountState(ctx, *m.JettonWallet)
	if err != nil {
		return nil, fmt.Errorf("follow message %s: %w", m.Hash, err)
	}
	if jettonState.lastLT <= out.createdLT {
		return &Delivery{Status: DeliveryPending}, nil
	}
	jettonTx, err := n.findTransaction(ctx, *m.JettonWallet, jettonState,
		func(tx *tlb.Transaction) bool { return tx.LT <= out.createdLT },
		func(tx *tlb.Transaction) bool { return isInternal(tx, m.Wallet, out.createdLT) })
	if err != nil {
		return nil, fmt.Errorf("follow message %s: %w", m.Hash, err)
	}
	if jettonTx == nil {
		return &Delivery{Status: DeliveryPending}, nil
	}

	internalTransfer := uint64(opInternalTransfer)
	transfer, err := sentMessage(jettonTx, &internalTransfer)
	if err != nil {
		return nil, fmt.Errorf("transaction %x: %w", jettonTx.Hash, err)
	}
	res.Fee.Add(res.Fee, jettonTx.TotalFees.Coins.Nano())
	if transfer == nil {
		res.Status, res.Reason = DeliveryFailed, fmt.Sprintf("transaction %x of the jetton wallet has not sent the jetton", jettonTx.Hash)
		return res, nil
	}
	res.Fee.Add(res.Fee, transfer.fwdFee)
	res.Status, res.MessageHash = DeliverySent, transfer.hash
	return res, nil
}

// findTransaction looks through the transactions of an account, the newest first, until
// tooOld. It returns nil if there is no match, and an error if the node does not have the
// history to tell.
func (n *Node) findTransaction(
	ctx context.Context,
	account Address,
	state *accountState,
	tooOld, match func(*tlb.Transaction) bool,
) (*tlb.Transaction, error) {
	lt, hash := state.lastLT, state.lastHash
	for range historyMaxPages {
		if lt == 0 {
			return nil, nil //nolint:nilnil // not found
		}
		txs, err := n.transactions(ctx, account, lt, hash)
		if err != nil {
			return nil, fmt.Errorf("get transactions of %s: %w", account, err)
		}
		for _, tx := range txs {
			if tooOld(tx) {
				return nil, nil //nolint:nilnil // not found
			}
			if match(tx) {
				return tx, nil
			}
		}
		last := txs[len(txs)-1]
		lt, hash = last.PrevTxLT, last.PrevTxHash
	}
	return nil, fmt.Errorf("too many transactions of %s", account)
}

// transactions returns a page of transactions, the newest first, starting with the given
// one. There is at least one.
func (n *Node) transactions(ctx context.Context, account Address, lt uint64, hash []byte) ([]*tlb.Transaction, error) {
	var res []struct {
		Data string `json:"data"`
	}
	get := func(limit, attempts int) error {
		return n.api.get(ctx, "getTransactions", url.Values{
			paramAddress: {account.RawString()}, "lt": {strconv.FormatUint(lt, 10)}, "hash": {hex.EncodeToString(hash)},
			"limit": {strconv.Itoa(limit)},
		}, attempts, &res)
	}
	// the api refuses the whole page if the node has deleted a part of it
	if pageErr := get(historyPageSize, 1); pageErr != nil {
		if err := get(1, apiAttempts); err != nil {
			return nil, err
		}
	}
	if len(res) == 0 {
		return nil, fmt.Errorf("transaction %x is missing", hash)
	}

	txs := make([]*tlb.Transaction, 0, len(res))
	for _, item := range res {
		c, err := parseBOC(item.Data)
		if err != nil {
			return nil, fmt.Errorf("decode transaction %x: %w", hash, err)
		}
		// every transaction has the hash of the previous one: none can be skipped
		if !bytes.Equal(c.Hash(), hash) {
			return nil, fmt.Errorf("got transaction %x instead of %x", c.Hash(), hash)
		}
		tx := new(tlb.Transaction)
		if err := tlb.Parse(tx, c); err != nil {
			return nil, fmt.Errorf("decode transaction %x: %w", hash, err)
		}
		tx.Hash = c.Hash()
		txs = append(txs, tx)
		hash = tx.PrevTxHash
	}
	return txs, nil
}

func isExternal(tx *tlb.Transaction, normalizedHash []byte) bool {
	if tx.IO.In == nil {
		return false
	}
	ext, ok := tx.IO.In.Msg.(*tlb.ExternalMessage)
	return ok && string(ext.NormalizedHash()) == string(normalizedHash)
}

func isInternal(tx *tlb.Transaction, from Address, createdLT uint64) bool {
	if tx.IO.In == nil {
		return false
	}
	in, ok := tx.IO.In.Msg.(*tlb.InternalMessage)
	if !ok || in.CreatedLT != createdLT {
		return false
	}
	src, ok := fromStd(in.SrcAddr)
	return ok && src.Equal(from)
}

type outMessage struct {
	hash      string
	createdLT uint64
	fwdFee    *big.Int
}

// sentMessage returns the first internal message sent by the transaction, with the given
// op if it is set. Bounced messages are not counted.
func sentMessage(tx *tlb.Transaction, op *uint64) (*outMessage, error) {
	if tx.IO.Out == nil || tx.IO.Out.List == nil {
		return nil, nil //nolint:nilnil // nothing is sent
	}
	items, err := tx.IO.Out.List.LoadAll()
	if err != nil {
		return nil, fmt.Errorf("out messages: %w", err)
	}
	for _, item := range items {
		// the hash is taken of the cell as is: an encoded again message may differ
		c, err := item.Value.LoadRefCell()
		if err != nil {
			return nil, fmt.Errorf("out message: %w", err)
		}
		var msg tlb.Message
		if err := tlb.Parse(&msg, c); err != nil {
			return nil, fmt.Errorf("out message: %w", err)
		}
		in, ok := msg.Msg.(*tlb.InternalMessage)
		if !ok || in.Bounced || (op != nil && !hasOp(in.Body, *op)) {
			continue
		}
		return &outMessage{hash: hex.EncodeToString(c.Hash()), createdLT: in.CreatedLT, fwdFee: in.FwdFee.Nano()}, nil
	}
	return nil, nil //nolint:nilnil // nothing is sent
}

func hasOp(body *cell.Cell, op uint64) bool {
	if body == nil || body.BitsSize() < 32 {
		return false
	}
	s, err := body.BeginParse()
	if err != nil {
		return false
	}
	v, err := s.LoadUInt(32)
	return err == nil && v == op
}
