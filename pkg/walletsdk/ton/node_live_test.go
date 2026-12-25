package ton

import (
	"context"
	"encoding/hex"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/xssnick/tonutils-go/tlb"
)

// TestLiveNode reads mainnet through TON HTTP API v2, nothing is sent:
//
//	DV_TON_NODE=https://node-ton.dv.net go test -run TestLiveNode ./pkg/walletsdk/ton
func TestLiveNode(t *testing.T) {
	addr := os.Getenv("DV_TON_NODE")
	if addr == "" {
		t.Skip("DV_TON_NODE is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	defer cancel()

	node := NewNode(NodeConfig{Address: addr})
	parse := func(s string) Address {
		a, err := ParseAddress(s)
		require.NoError(t, err)
		return a
	}
	usdt := parse("0:b113a994b5024a16719f69139328eb759596c38a25f59028b146fecdc3621dfe")
	owner := parse("UQCFJEP4WZ_mpdo0_kMEmsTgvrMHG7K_tWY16pQhKHwoOtFz")

	wallet, err := node.JettonWallet(ctx, usdt, owner)
	require.NoError(t, err)
	require.Equal(t, "0:32081d54752b9340a75c777a94af0483f07329dd296eb4f915bb45e477b93f8a", wallet.RawString())

	empty, err := node.Account(ctx, Address{Hash: [32]byte{1, 2, 3}})
	require.NoError(t, err)
	require.Zero(t, empty.Balance.Sign())
	require.Nil(t, empty.PublicKey)

	// a wallet that sends USDT through an external message, found in the last transactions
	// of the jetton wallets that credit a busy owner
	sent := findUSDTSender(ctx, t, node, wallet)
	acc, err := node.Account(ctx, sent.Wallet)
	require.NoError(t, err)
	t.Logf("sender %s seqno %d deployed %v", sent.Wallet, acc.Seqno, acc.PublicKey != nil)

	d, err := node.Delivery(ctx, sent)
	require.NoError(t, err)
	t.Logf("message %s: status %d credits by %s, fee %s nanograms, %s", sent.Hash, d.Status, d.MessageHash, d.Fee, d.Reason)
	require.Equal(t, DeliverySent, d.Status)

	// a message that does not exist: pending before the expiration, expired after it
	missing := SentMessage{Wallet: sent.Wallet, Seqno: acc.Seqno - 1, Hash: hex.EncodeToString(make([]byte, 32)), ValidUntil: time.Now().Add(time.Minute)}
	d, err = node.Delivery(ctx, missing)
	require.NoError(t, err)
	require.Equal(t, DeliveryPending, d.Status)
	missing.ValidUntil = time.Now().Add(-5 * time.Minute)
	d, err = node.Delivery(ctx, missing)
	require.NoError(t, err)
	require.Equal(t, DeliveryExpired, d.Status)

	// the api answers, but another node may have accepted a refused message
	err = node.Send(ctx, []byte{1, 2, 3})
	require.ErrorContains(t, err, "http status 500")
	require.NotErrorIs(t, err, ErrRejected)
}

func findUSDTSender(ctx context.Context, t *testing.T, node *Node, busy Address) (sent SentMessage) {
	t.Helper()
	find := func(account Address, tooOld, match func(*tlb.Transaction) bool) *tlb.Transaction {
		state, err := node.accountState(ctx, account)
		if err != nil {
			return nil
		}
		tx, err := node.findTransaction(ctx, account, state, tooOld, match)
		if err != nil {
			return nil
		}
		return tx
	}

	found := false
	find(busy, func(*tlb.Transaction) bool { return found }, func(tx *tlb.Transaction) bool {
		in, ok := tx.IO.In.Msg.(*tlb.InternalMessage)
		if !ok || !hasOp(in.Body, opInternalTransfer) {
			return false
		}
		from, _ := fromStd(in.SrcAddr)
		// jetton wallet of the sender -> its transaction -> the wallet
		jettonTx := find(from, func(tx *tlb.Transaction) bool { return tx.LT < in.CreatedLT-1_000_000 }, func(tx *tlb.Transaction) bool {
			op := uint64(opInternalTransfer)
			out, err := sentMessage(tx, &op)
			return err == nil && out != nil && out.createdLT == in.CreatedLT
		})
		if jettonTx == nil {
			return false
		}
		req, ok := jettonTx.IO.In.Msg.(*tlb.InternalMessage)
		if !ok {
			return false
		}
		owner, _ := fromStd(req.SrcAddr)
		acc, err := node.Account(ctx, owner)
		if err != nil || acc.PublicKey == nil || acc.Seqno == 0 {
			return false
		}
		walletTx := find(owner, func(tx *tlb.Transaction) bool { return tx.LT < req.CreatedLT-1_000_000 }, func(tx *tlb.Transaction) bool {
			out, err := sentMessage(tx, nil)
			return err == nil && out != nil && out.createdLT == req.CreatedLT
		})
		if walletTx == nil {
			return false
		}
		ext, ok := walletTx.IO.In.Msg.(*tlb.ExternalMessage)
		if !ok {
			return false
		}
		found = true
		sent = SentMessage{
			Wallet: owner, Hash: hex.EncodeToString(ext.NormalizedHash()), Seqno: acc.Seqno - 1,
			ValidUntil: time.Unix(int64(walletTx.Now), 0).Add(time.Minute), JettonWallet: &from,
		}
		return true
	})
	require.True(t, found, "no external sender among the last transactions")
	return sent
}
