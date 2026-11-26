package ton

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNormalizeAddress(t *testing.T) {
	for _, testnet := range []bool{false, true} {
		sdk := NewWalletSDK(testnet)
		stored, err := sdk.AddressWallet(testMnemonic12, "", 0)
		require.NoError(t, err)

		addr, err := ParseAddress(stored)
		require.NoError(t, err)

		bounceable := addr
		bounceable.Bounceable = true
		otherNetwork := addr
		otherNetwork.TestOnly = !testnet

		for _, in := range []string{stored, addr.RawString(), bounceable.String(), otherNetwork.String()} {
			got, err := sdk.NormalizeAddress(in)
			require.NoError(t, err, in)
			require.Equal(t, stored, got, "testnet=%v input=%s", testnet, in)
		}
	}

	_, err := NewWalletSDK(false).NormalizeAddress("not-an-address")
	require.ErrorIs(t, err, ErrInvalidAddress)

	_, err = NewWalletSDK(false).NormalizeAddress("5:" + "00000000000000000000000000000000000000000000000000000000000000ff")
	require.ErrorIs(t, err, ErrInvalidAddress)
}
