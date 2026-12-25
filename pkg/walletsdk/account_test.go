package walletsdk_test

import (
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/dv-net/dv-processing/pkg/walletsdk"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	"github.com/stretchr/testify/require"
)

func testnetConfig() walletsdk.Config {
	var c walletsdk.Config
	c.Bitcoin.Network = "testnet"
	c.Litecoin.Network = "testnet"
	c.BitcoinCash.Network = "testnet"
	c.Dogecoin.Network = "testnet"
	return c
}

// TestAddressFromAccountParity checks that the address derived from the public account key is
// the address AddressWallet derives from the mnemonic, for every blockchain and address type:
// wallets issued before the switch to account keys must keep their addresses.
func TestAddressFromAccountParity(t *testing.T) {
	mnemonics := []struct{ mnemonic, passphrase string }{
		{"abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about", ""},
		{"abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about", "pass"},
		{"legal winner thank year wave sausage worth useful legal winner thank yellow", "TREZOR"},
		{"zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo vote", ""},
	}
	sequences := []uint32{0, 1, 2, 17, 255, 1000, 1<<31 - 1}

	for _, network := range []struct {
		name string
		conf walletsdk.Config
	}{{"mainnet", walletsdk.Config{}}, {"testnet", testnetConfig()}} {
		sdk := walletsdk.New(network.conf)

		for mi, m := range mnemonics {
			keys, err := sdk.AccountKeys(m.mnemonic, m.passphrase)
			require.NoError(t, err)

			for _, key := range keys {
				for _, blockchain := range wconstants.AllBlockchains {
					if !walletsdk.HasAccountKey(blockchain) {
						continue
					}
					chain, err := walletsdk.AccountChainOf(blockchain)
					require.NoError(t, err)
					if chain != key.Chain {
						continue
					}

					t.Run(fmt.Sprintf("%s/%d/%s/%s", network.name, mi, blockchain, key.AddressType), func(t *testing.T) {
						for _, seq := range sequences {
							want, err := sdk.AddressWallet(blockchain, key.AddressType, m.mnemonic, m.passphrase, seq)
							require.NoError(t, err)

							got, err := sdk.AddressFromAccount(blockchain, key, seq)
							require.NoError(t, err)
							require.Equal(t, want, got, "sequence %d", seq)
						}
					})
				}
			}
		}
	}
}

func TestAccountKeysSet(t *testing.T) {
	sdk := walletsdk.New(walletsdk.Config{})
	keys, err := sdk.AccountKeys("abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about", "")
	require.NoError(t, err)

	// every blockchain but TON has an account key for its default and hot wallet address types
	for _, blockchain := range wconstants.AllBlockchains {
		if blockchain == wconstants.BlockchainTypeTON {
			require.False(t, walletsdk.HasAccountKey(blockchain))
			continue
		}
		chain, err := walletsdk.AccountChainOf(blockchain)
		require.NoError(t, err)

		found := false
		for _, key := range keys {
			found = found || key.Chain == chain
			require.Len(t, key.PublicKey, 33)
			require.Len(t, key.ChainCode, 32)
		}
		require.True(t, found, blockchain)
	}

	_, err = sdk.AccountKeys("not a mnemonic", "")
	require.Error(t, err)
}

func TestAddressFromAccountRejects(t *testing.T) {
	sdk := walletsdk.New(walletsdk.Config{})
	keys, err := sdk.AccountKeys("abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about", "")
	require.NoError(t, err)

	var evmKey walletsdk.AccountKey
	for _, key := range keys {
		if key.Chain == walletsdk.AccountChainEVM {
			evmKey = key
		}
	}

	t.Run("key of another chain", func(t *testing.T) {
		_, err := sdk.AddressFromAccount(wconstants.BlockchainTypeTron, evmKey, 0)
		require.Error(t, err)
	})

	t.Run("wrong path", func(t *testing.T) {
		k := evmKey
		k.Path = "m/44'/195'/0'/0"
		_, err := sdk.AddressFromAccount(wconstants.BlockchainTypeEthereum, k, 0)
		require.Error(t, err)
	})

	t.Run("hardened sequence", func(t *testing.T) {
		_, err := sdk.AddressFromAccount(wconstants.BlockchainTypeEthereum, evmKey, 1<<31)
		require.Error(t, err)
	})
}

// TestAccountKeysMatchSigner compares the account keys with testdata/account_keys_signer.txt,
// printed by dv-signer derive.Account for the same mnemonic and passphrase: processing derives
// addresses from the keys the signer will hand out, so both must be the same.
func TestAccountKeysMatchSigner(t *testing.T) {
	want, err := os.ReadFile("testdata/account_keys_signer.txt")
	require.NoError(t, err)

	keys, err := walletsdk.New(walletsdk.Config{}).AccountKeys("legal winner thank year wave sausage worth useful legal winner thank yellow", "pass")
	require.NoError(t, err)

	var got strings.Builder
	for _, k := range keys {
		fmt.Fprintln(&got, k.Chain, k.Path, hex.EncodeToString(k.PublicKey), hex.EncodeToString(k.ChainCode))
	}
	require.Equal(t, string(want), got.String())
}
