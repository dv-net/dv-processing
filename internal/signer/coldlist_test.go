package signer_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

func TestColdList(t *testing.T) {
	l := &signer.ColdList{
		ActiveFrom: time.Unix(1000, 0),
		Addresses: []string{
			"0xabcdef0000000000000000000000000000000001",
			"bc1qw508d6qejxtdg4y5r3zarvary0c5xw7kv8f3t4",
			"qpm2qsznhks23z7629mms6s4cwef74vcwvy22gdx6a",
			"1BvBMSEYstWetqTFn5Au4m4GFg7xJaNVN2",
			"TJRabPrwbZy45sbavfcjinPJC18kjpRTv8",
		},
	}

	require.True(t, l.Contains(wconstants.BlockchainTypeEthereum, "0xABCDEF0000000000000000000000000000000001"))
	require.True(t, l.Contains(wconstants.BlockchainTypeBinanceSmartChain, "0xabcdef0000000000000000000000000000000001"))
	require.True(t, l.Contains(wconstants.BlockchainTypeBitcoin, "BC1QW508D6QEJXTDG4Y5R3ZARVARY0C5XW7KV8F3T4"))
	require.True(t, l.Contains(wconstants.BlockchainTypeBitcoinCash, "bitcoincash:qpm2qsznhks23z7629mms6s4cwef74vcwvy22gdx6a"))
	require.True(t, l.Contains(wconstants.BlockchainTypeBitcoin, "1BvBMSEYstWetqTFn5Au4m4GFg7xJaNVN2"))
	require.False(t, l.Contains(wconstants.BlockchainTypeBitcoin, "1bvbmseystwetqtfn5au4m4gfg7xjanvn2"), "base58 is case-sensitive")
	require.True(t, l.Contains(wconstants.BlockchainTypeTron, "TJRabPrwbZy45sbavfcjinPJC18kjpRTv8"))
	require.False(t, l.Contains(wconstants.BlockchainTypeEthereum, "0xabcdef0000000000000000000000000000000002"))

	require.False(t, l.Active(time.Unix(999, 0)))
	require.True(t, l.Active(time.Unix(1000, 0)))

	require.Equal(t, "evm", signer.ColdListChain(wconstants.BlockchainTypePolygon))
	require.Equal(t, "bitcoin", signer.ColdListChain(wconstants.BlockchainTypeBitcoin))
}
