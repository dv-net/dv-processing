package ton

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/xssnick/tonutils-go/address"
	"github.com/xssnick/tonutils-go/tlb"
	"github.com/xssnick/tonutils-go/tvm/cell"
)

const (
	// AssetDecimals is the number of decimals of GRAM.
	AssetDecimals = 9

	opSignedExternal   = 0x7369676e // wallet v5: "sign"
	opSendMsg          = 0x0ec3c86d // out_action send_msg
	opJettonTransfer   = 0x0f8a7ea5 // TEP-74
	opInternalTransfer = 0x178d4519 // TEP-74, sent by a jetton wallet to the recipient's one

	// fees are paid from the balance (1), errors of the action are ignored (2): the wallet
	// v5 refuses external messages without the latter
	sendMode = 3

	// nanograms forwarded to the recipient of a jetton: its wallet gets transfer_notification
	jettonForwardAmount = 1

	signatureBits = 512
)

// Network fees are not estimated: prices are set by the network config and change rarely,
// and what is not spent stays on the wallet or returns to it.
var (
	// TransferFee is kept for the fees of a wallet message, in nanograms: about 0.001 GRAM
	// is spent, more by the first message of a wallet, which deploys it.
	TransferFee = big.NewInt(5_000_000)
	// JettonAttached is attached to a jetton transfer, in nanograms: it pays for the jetton
	// wallets, including the creation of the recipient's one. The rest returns.
	JettonAttached = big.NewInt(50_000_000)
	// JettonTransferCost is what a wallet needs to send a jetton, in nanograms.
	JettonTransferCost = new(big.Int).Add(TransferFee, JettonAttached)
)

// JettonTransfer turns a Transfer into a jetton one.
type JettonTransfer struct {
	// Wallet is the jetton wallet of the sender.
	Wallet Address
	// ResponseTo receives the unspent part of JettonAttached.
	ResponseTo Address
}

// Transfer is a message of a wallet v5r1 with a single transfer.
type Transfer struct {
	WalletID   uint32
	Seqno      uint32
	ValidUntil time.Time
	// To receives the value: for a jetton its new owner.
	To Address
	// Amount in nanograms or in the units of the jetton.
	Amount *big.Int
	Jetton *JettonTransfer
}

// WalletID is the wallet_id of the SDK wallets.
func (s *WalletSDK) WalletID() uint32 { return walletID(basechain, s.chainParams.GlobalID, 0) }

// Body builds the unsigned message body. dv-signer signs only this very encoding.
//
// A native transfer is sent non-bounceable: the value is credited to the address given by
// the owner even if nothing is deployed there.
func (t Transfer) Body() (*cell.Cell, error) {
	if t.Amount == nil || t.Amount.Sign() <= 0 {
		return nil, errors.New("amount must be positive")
	}

	to, value := t.To, t.Amount
	if t.Jetton != nil {
		to, value = t.Jetton.Wallet, JettonAttached
	}

	// int_msg_info: ihr_disabled, bounce, bounced = 0, src = addr_none
	msg := cell.BeginCell().MustStoreUInt(0b01, 2).MustStoreBoolBit(t.Jetton != nil).MustStoreUInt(0, 1+2)
	if err := errors.Join(
		msg.StoreAddr(to.std()),
		msg.StoreBigCoins(value),
		msg.StoreUInt(0, 1+4+4), // extra currencies, ihr_fee, fwd_fee
		msg.StoreUInt(0, 64),    // created_lt
		msg.StoreUInt(0, 32+1),  // created_at, state init
	); err != nil {
		return nil, err
	}

	if t.Jetton != nil {
		body := cell.BeginCell().MustStoreUInt(opJettonTransfer, 32).MustStoreUInt(0, 64)
		if err := errors.Join(
			body.StoreBigCoins(t.Amount),
			body.StoreAddr(t.To.std()),
			body.StoreAddr(t.Jetton.ResponseTo.std()),
			body.StoreUInt(0, 1), // no custom payload
			body.StoreBigCoins(big.NewInt(jettonForwardAmount)),
			body.StoreUInt(0, 1), // empty forward payload
			msg.StoreUInt(1, 1),
			msg.StoreRef(body.EndCell()),
		); err != nil {
			return nil, err
		}
	} else if err := msg.StoreUInt(0, 1); err != nil {
		return nil, err
	}

	actions := cell.BeginCell().MustStoreUInt(opSendMsg, 32).MustStoreUInt(sendMode, 8).
		MustStoreRef(cell.BeginCell().EndCell()).MustStoreRef(msg.EndCell()).EndCell()

	return cell.BeginCell().
		MustStoreUInt(opSignedExternal, 32).
		MustStoreUInt(uint64(t.WalletID), 32).
		MustStoreUInt(uint64(t.ValidUntil.Unix()), 32). //nolint:gosec // positive
		MustStoreUInt(uint64(t.Seqno), 32).
		MustStoreUInt(1, 1).MustStoreRef(actions). // basic actions
		MustStoreUInt(0, 1).                       // no extended actions
		EndCell(), nil
}

// CheckSigned checks that the external message is body signed by the key of wallet and
// returns its normalized hash (TEP-467, hex), by which explorers find the transaction.
// publicKey is the key of a deployed wallet; nil if the message must deploy it.
func CheckSigned(message []byte, body *cell.Cell, wallet Address, publicKey ed25519.PublicKey) (string, error) {
	root, err := cell.FromBOC(message)
	if err != nil {
		return "", fmt.Errorf("decode message: %w", err)
	}
	var ext tlb.ExternalMessage
	if err := tlb.Parse(&ext, root); err != nil {
		return "", fmt.Errorf("decode external message: %w", err)
	}
	if ext.Body == nil || ext.DstAddr == nil || ext.DstAddr.StringRaw() != wallet.RawString() {
		return "", errors.New("the message is sent to another wallet")
	}

	if publicKey == nil {
		if publicKey, err = deployKey(ext.StateInit, wallet); err != nil {
			return "", err
		}
	}

	s, err := ext.Body.BeginParse()
	if err != nil {
		return "", fmt.Errorf("decode body: %w", err)
	}
	if s.BitsLeft() != body.BitsSize()+signatureBits {
		return "", errors.New("the signed body differs from the built one")
	}
	bits, err := s.LoadSlice(body.BitsSize())
	if err != nil {
		return "", fmt.Errorf("decode body: %w", err)
	}
	signature, err := s.LoadSlice(signatureBits)
	if err != nil {
		return "", fmt.Errorf("decode signature: %w", err)
	}
	unsigned := cell.BeginCell().MustStoreSlice(bits, body.BitsSize())
	for s.RefsNum() > 0 {
		ref, err := s.LoadRefCell()
		if err != nil {
			return "", fmt.Errorf("decode body: %w", err)
		}
		if err := unsigned.StoreRef(ref); err != nil {
			return "", fmt.Errorf("decode body: %w", err)
		}
	}
	if !bytes.Equal(unsigned.EndCell().Hash(), body.Hash()) {
		return "", errors.New("the signed body differs from the built one")
	}
	if !ed25519.Verify(publicKey, body.Hash(), signature) {
		return "", errors.New("the message is not signed by the key of the wallet")
	}

	return hex.EncodeToString(ext.NormalizedHash()), nil
}

// deployKey returns the public key of the wallet that a state init deploys.
func deployKey(init *tlb.StateInit, wallet Address) (ed25519.PublicKey, error) {
	if init == nil {
		return nil, errors.New("the first message of a wallet has no state init")
	}
	c, err := tlb.ToCell(init)
	if err != nil {
		return nil, fmt.Errorf("state init: %w", err)
	}
	if !bytes.Equal(c.Hash(), wallet.Hash[:]) {
		return nil, errors.New("the state init is of another wallet")
	}
	_, key, err := walletData(init.Data)
	return key, err
}

// walletData reads seqno and the public key from the data of a wallet v5r1.
func walletData(data *cell.Cell) (seqno uint32, key ed25519.PublicKey, err error) {
	if data == nil {
		return 0, nil, errors.New("wallet without data")
	}
	s, err := data.BeginParse()
	if err != nil {
		return 0, nil, fmt.Errorf("wallet data: %w", err)
	}
	if _, err = s.LoadUInt(1); err != nil { // signature is allowed
		return 0, nil, fmt.Errorf("wallet data: %w", err)
	}
	n, err := s.LoadUInt(32)
	if err != nil {
		return 0, nil, fmt.Errorf("wallet seqno: %w", err)
	}
	if _, err = s.LoadUInt(32); err != nil { // wallet id
		return 0, nil, fmt.Errorf("wallet data: %w", err)
	}
	if key, err = s.LoadSlice(256); err != nil {
		return 0, nil, fmt.Errorf("wallet public key: %w", err)
	}
	return uint32(n), key, nil //nolint:gosec // 32 bits
}

func (a Address) std() *address.Address {
	return address.NewAddress(0, byte(a.Workchain), a.Hash[:]) //nolint:gosec // two's complement
}

func fromStd(a *address.Address) (Address, bool) {
	if a == nil || a.Type() != address.StdAddress {
		return Address{}, false
	}
	res := Address{Workchain: int8(a.Workchain())} //nolint:gosec // std addresses have an 8-bit workchain
	copy(res.Hash[:], a.Data())
	return res, true
}
