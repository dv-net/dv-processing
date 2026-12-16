package wallets

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

func TestValidateColdItems(t *testing.T) {
	item := func(b wconstants.BlockchainType) ColdWalletsOfBlockchain {
		return ColdWalletsOfBlockchain{Blockchain: b}
	}

	require.NoError(t, ValidateColdItems([]ColdWalletsOfBlockchain{item(wconstants.BlockchainTypeTron)}))
	require.NoError(t, ValidateColdItems([]ColdWalletsOfBlockchain{
		item(wconstants.BlockchainTypeEthereum), item(wconstants.BlockchainTypeBinanceSmartChain), item(wconstants.BlockchainTypeArbitrum),
	}), "EVM blockchains are one dv-signer chain")

	require.Error(t, ValidateColdItems(nil))
	require.Error(t, ValidateColdItems([]ColdWalletsOfBlockchain{item("nope")}))
	require.ErrorIs(t, ValidateColdItems([]ColdWalletsOfBlockchain{
		item(wconstants.BlockchainTypeEthereum), item(wconstants.BlockchainTypeEthereum),
	}), ErrColdDuplicateBlockchain)
	require.NoError(t, ValidateColdItems([]ColdWalletsOfBlockchain{
		item(wconstants.BlockchainTypeEthereum), item(wconstants.BlockchainTypeTron), item(wconstants.BlockchainTypeBitcoin),
	}), "several dv-signer chains are attested with one code")
}
