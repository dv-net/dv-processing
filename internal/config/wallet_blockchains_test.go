package config

import (
	"testing"

	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	"github.com/stretchr/testify/require"
)

func TestWalletBlockchains(t *testing.T) {
	var conf Blockchain
	require.NotContains(t, conf.WalletBlockchains(), wconstants.BlockchainTypeTON)
	require.Len(t, conf.WalletBlockchains(), len(wconstants.AllBlockchains)-1, "the others do not depend on enabled")

	conf.TON.Enabled = true
	require.Equal(t, wconstants.AllBlockchains, conf.WalletBlockchains())
}
