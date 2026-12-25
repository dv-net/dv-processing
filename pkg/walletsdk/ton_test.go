package walletsdk_test

import (
	"testing"

	"github.com/dv-net/dv-processing/pkg/walletsdk"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	"github.com/stretchr/testify/require"
)

const tonTestMnemonic = "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about"

// Addresses match Tonkeeper / OKX after importing tonTestMnemonic (account index = sequence).
func TestSDKTON(t *testing.T) {
	tests := []struct {
		name    string
		network string
		seq     uint32
		address string
	}{
		{name: "mainnet seq 0", network: "mainnet", seq: 0, address: "UQBHyu-oZVDHRYQ1-rKlGqpHy5yAqanPBirEQNMNOmfHLtaT"},
		{name: "mainnet seq 1", network: "mainnet", seq: 1, address: "UQAockb65N9NqreZHrYfhipG94Q_gZYTBkV0mvaopLEEzOgi"},
		{name: "default network is mainnet", network: "", seq: 0, address: "UQBHyu-oZVDHRYQ1-rKlGqpHy5yAqanPBirEQNMNOmfHLtaT"},
		{name: "testnet seq 0", network: "testnet", seq: 0, address: "0QCf9EYCGEnzNflKo0BRm4IM0g2i094C_uqgJBSBmHZMUG87"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sdk := walletsdk.New(walletsdk.Config{TON: walletsdk.TonConfig{Network: tt.network}})

			address, err := sdk.AddressWallet(wconstants.BlockchainTypeTON, "", tonTestMnemonic, "", tt.seq)
			require.NoError(t, err)
			require.Equal(t, tt.address, address)
			require.True(t, sdk.ValidateAddress(wconstants.BlockchainTypeTON, address))

			secret, err := sdk.AddressSecret(wconstants.BlockchainTypeTON, address, tonTestMnemonic, "", tt.seq)
			require.NoError(t, err)
			require.Len(t, secret, 64)

			public, err := sdk.AddressPublic(wconstants.BlockchainTypeTON, address, tonTestMnemonic, "", tt.seq)
			require.NoError(t, err)
			require.Len(t, public, 64)

			generated, err := sdk.GenerateAddress(wconstants.BlockchainTypeTON, "", tonTestMnemonic, "", tt.seq)
			require.NoError(t, err)
			require.Equal(t, walletsdk.GenerateAddress{Address: address, PublicKey: public, PrivateKey: secret}, *generated)
		})
	}
}
