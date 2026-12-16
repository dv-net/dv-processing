package signerpb

import (
	"crypto/ed25519"
	"crypto/rand"
	"testing"

	signerv1 "github.com/dv-net/dv-signer/api/signer/v1"
	"github.com/dv-net/dv-signer/pkg/attest"
	"github.com/stretchr/testify/require"
)

func TestColdListEmpty(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	cl := &signerv1.ColdWalletList{KeyId: "k1", Chain: signerv1.Chain_CHAIN_TRON, Version: 2, ActiveFrom: 100}
	msg, err := attest.ColdWalletList{KeyID: cl.GetKeyId(), Chain: uint32(cl.GetChain()), Version: cl.GetVersion(), ActiveFrom: cl.GetActiveFrom()}.Message()
	require.NoError(t, err)
	cl.Signature = ed25519.Sign(priv, msg)

	list, err := ColdList(pub, "tron", cl)
	require.NoError(t, err)
	require.NotNil(t, list.Addresses, "an empty list is stored as an empty array, not NULL")
	require.Empty(t, list.Addresses)
}
