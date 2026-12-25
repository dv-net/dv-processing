package models

import (
	"testing"

	commonv1 "github.com/dv-net/dv-processing/api/processing/common/v1"
	"github.com/dv-net/dv-processing/internal/constants"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	"github.com/stretchr/testify/require"
)

// Every supported blockchain must be reachable through the public API.
func TestBlockchainTypePbRoundTrip(t *testing.T) {
	for _, blockchain := range wconstants.AllBlockchains {
		pb := ConvertBlockchainTypeToPb(blockchain)
		require.NotEqual(t, commonv1.Blockchain_BLOCKCHAIN_UNSPECIFIED, pb, blockchain)
		require.Equal(t, pb, constants.BlockchainTypeToPB(blockchain), blockchain)

		back, err := ConvertBlockchainType(pb)
		require.NoError(t, err, blockchain)
		require.Equal(t, blockchain, back)
	}
}

func TestConvertBlockchainTypeTON(t *testing.T) {
	res, err := ConvertBlockchainType(commonv1.Blockchain_BLOCKCHAIN_TON)
	require.NoError(t, err)
	require.Equal(t, wconstants.BlockchainTypeTON, res)
}
