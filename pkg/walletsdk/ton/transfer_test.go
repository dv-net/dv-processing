package ton

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/xssnick/tonutils-go/address"
	"github.com/xssnick/tonutils-go/tlb"
	"github.com/xssnick/tonutils-go/ton/wallet"
	"github.com/xssnick/tonutils-go/tvm/cell"
)

const vectorMnemonic = "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about"

// vector is a message built and signed by @ton/ton (WalletContractV5R1, mainnet) with the
// keys of vectorMnemonic. dv-signer is tested with the same file: it refuses a body that
// differs in a single bit.
type vector struct {
	Name           string
	Sequence       uint32
	Kind           string
	Seqno          uint32
	Amount         string
	ValidUntil     int64  `json:"valid_until"`
	Wallet         string `json:"wallet"`
	Processing     string `json:"processing"`
	JettonWallet   string `json:"jetton_wallet"`
	Destination    string
	UnsignedBody   string `json:"unsigned_body"`
	Signature      string
	NormalizedHash string `json:"normalized_hash"`
}

func mustAddress(t *testing.T, s string) Address {
	t.Helper()
	a, err := ParseAddress(s)
	require.NoError(t, err)
	return a
}

func (v vector) body(t *testing.T) *cell.Cell {
	t.Helper()
	amount, ok := new(big.Int).SetString(v.Amount, 10)
	require.True(t, ok)
	tr := Transfer{
		WalletID: NewWalletSDK(&MainNetParams).WalletID(), Seqno: v.Seqno, ValidUntil: time.Unix(v.ValidUntil, 0),
		To: mustAddress(t, v.Destination), Amount: amount,
	}
	if v.Kind == "j" {
		tr.Jetton = &JettonTransfer{Wallet: mustAddress(t, v.JettonWallet), ResponseTo: mustAddress(t, v.Processing)}
	}
	body, err := tr.Body()
	require.NoError(t, err)
	return body
}

// message is what dv-signer returns.
func message(t *testing.T, body *cell.Cell, signature []byte, from Address, init *tlb.StateInit) []byte {
	t.Helper()
	signed := body.ToBuilder().MustStoreSlice(signature, signatureBits).EndCell()
	b := cell.BeginCell().MustStoreUInt(0b1000, 4).MustStoreAddr(from.std()).MustStoreUInt(0, 4)
	if init != nil {
		c, err := tlb.ToCell(init)
		require.NoError(t, err)
		b.MustStoreUInt(0b11, 2).MustStoreRef(c)
	} else {
		b.MustStoreUInt(0, 1)
	}
	return b.MustStoreUInt(1, 1).MustStoreRef(signed).EndCell().ToBOC()
}

// walletInit is the state init of a wallet v5r1.
func walletInit(t *testing.T, key ed25519.PublicKey) *tlb.StateInit {
	t.Helper()
	init, err := wallet.GetStateInit(key, wallet.ConfigV5R1Final{NetworkGlobalID: MainNetParams.GlobalID}, 0)
	require.NoError(t, err)
	return init
}

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	require.NoError(t, err)
	return b
}

func TestTransferVectors(t *testing.T) {
	raw, err := os.ReadFile("testdata/wallet_v5r1.json")
	require.NoError(t, err)
	var vectors []vector
	require.NoError(t, json.Unmarshal(raw, &vectors))
	require.NotEmpty(t, vectors)
	sdk := NewWalletSDK(&MainNetParams)

	for _, v := range vectors {
		t.Run(v.Name, func(t *testing.T) {
			body := v.body(t)
			want, err := cell.FromBOC(mustHex(t, v.UnsignedBody))
			require.NoError(t, err)
			require.Equal(t, want.Hash(), body.Hash())

			key, from, err := sdk.GenerateKey(vectorMnemonic, "", v.Sequence)
			require.NoError(t, err)
			require.Equal(t, v.Wallet, from.String())
			pub, ok := key.Public().(ed25519.PublicKey)
			require.True(t, ok)
			signature := mustHex(t, v.Signature)

			// a deployed wallet
			hash, err := CheckSigned(message(t, body, signature, from, nil), body, from, pub)
			require.NoError(t, err)
			require.Equal(t, v.NormalizedHash, hash)

			// a message that deploys the wallet: the hash does not depend on the state init
			init := walletInit(t, pub)
			hash, err = CheckSigned(message(t, body, signature, from, init), body, from, nil)
			require.NoError(t, err)
			require.Equal(t, v.NormalizedHash, hash)

			_, err = CheckSigned(message(t, body, signature, from, nil), body, from, nil)
			require.ErrorContains(t, err, "no state init")

			_, otherWallet, err := sdk.GenerateKey(vectorMnemonic, "", v.Sequence+1)
			require.NoError(t, err)
			_, err = CheckSigned(message(t, body, signature, otherWallet, nil), body, from, pub)
			require.ErrorContains(t, err, "another wallet")
			_, err = CheckSigned(message(t, body, signature, otherWallet, init), body, otherWallet, nil)
			require.ErrorContains(t, err, "another wallet")

			forged := append([]byte{}, signature...)
			forged[10] ^= 1
			_, err = CheckSigned(message(t, body, forged, from, nil), body, from, pub)
			require.ErrorContains(t, err, "not signed by the key")

			changed := v
			changed.Seqno++
			_, err = CheckSigned(message(t, changed.body(t), ed25519.Sign(key, changed.body(t).Hash()), from, nil), body, from, pub)
			require.ErrorContains(t, err, "differs from the built one")
		})
	}
}

func TestTransferAmount(t *testing.T) {
	for _, amount := range []*big.Int{nil, big.NewInt(0), big.NewInt(-1)} {
		_, err := Transfer{Amount: amount}.Body()
		require.Error(t, err)
	}
}

func TestStdAddress(t *testing.T) {
	for _, s := range []string{"0:32081d54752b9340a75c777a94af0483f07329dd296eb4f915bb45e477b93f8a", "-1:5555555555555555555555555555555555555555555555555555555555555555"} {
		a := mustAddress(t, s)
		require.Equal(t, s, a.std().StringRaw())
		back, ok := fromStd(a.std())
		require.True(t, ok)
		require.True(t, back.Equal(a))
	}
	_, ok := fromStd(address.NewAddressNone())
	require.False(t, ok)
}
