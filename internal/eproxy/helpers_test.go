package eproxy

import (
	"testing"

	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	"github.com/stretchr/testify/require"
)

func TestIsSupported(t *testing.T) {
	for _, bc := range wconstants.AllBlockchains {
		require.True(t, IsSupported(bc), bc)
	}
	require.False(t, IsSupported(wconstants.BlockchainType("unknown")))
}
