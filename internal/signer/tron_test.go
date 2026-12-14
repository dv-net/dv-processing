package signer_test

import (
	"crypto/sha256"
	"testing"

	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/fbsobreira/gotron-sdk/pkg/address"
	"github.com/fbsobreira/gotron-sdk/pkg/proto/core"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

func signTron(t *testing.T, tx *core.Transaction) (*core.Transaction, string) {
	t.Helper()

	key, err := crypto.GenerateKey()
	require.NoError(t, err)

	raw, err := proto.Marshal(tx.GetRawData())
	require.NoError(t, err)
	hash := sha256.Sum256(raw)
	sig, err := crypto.Sign(hash[:], key)
	require.NoError(t, err)

	signed := proto.Clone(tx).(*core.Transaction) //nolint:forcetypeassert
	signed.Signature = append(signed.Signature, sig)

	return signed, address.PubkeyToAddress(key.PublicKey).String()
}

func TestCheckSignedTron(t *testing.T) {
	unsigned := &core.Transaction{RawData: &core.TransactionRaw{
		RefBlockBytes: []byte{1, 2},
		Expiration:    1_800_000_000_000,
		FeeLimit:      30_000_000,
	}}

	signed, from := signTron(t, unsigned)
	require.NoError(t, signer.CheckSignedTron(unsigned, signed, from))

	t.Run("another signer", func(t *testing.T) {
		_, other := signTron(t, unsigned)
		require.Error(t, signer.CheckSignedTron(unsigned, signed, other))
	})

	t.Run("changed raw data", func(t *testing.T) {
		changed := proto.Clone(signed).(*core.Transaction) //nolint:forcetypeassert
		changed.RawData.FeeLimit = 1_000_000_000
		require.Error(t, signer.CheckSignedTron(unsigned, changed, from))
	})

	t.Run("no new signature", func(t *testing.T) {
		require.Error(t, signer.CheckSignedTron(unsigned, unsigned, from))
	})

	t.Run("two new signatures", func(t *testing.T) {
		twice := proto.Clone(signed).(*core.Transaction) //nolint:forcetypeassert
		twice.Signature = append(twice.Signature, twice.Signature[0])
		require.Error(t, signer.CheckSignedTron(unsigned, twice, from))
	})

	t.Run("empty result", func(t *testing.T) {
		require.Error(t, signer.CheckSignedTron(unsigned, nil, from))
	})
}
