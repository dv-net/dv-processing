package config

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dv-net/dv-processing/internal/constants"
)

func TestTONNodeAddress(t *testing.T) {
	for address, ok := range map[string]bool{
		"https://node-ton.dv.net": true,
		"http://10.0.2.11:8081":   true,
		"":                        false,
		"127.0.0.1:43679":         false, // a liteserver
		"node-ton.dv.net":         false,
	} {
		conf := TONBlockchain{Enabled: true, Node: TONNode{Address: address}}
		require.Equal(t, ok, conf.Validate() == nil, address)
		conf.Enabled = false
		require.NoError(t, conf.Validate(), address)
	}

	node := TONBlockchain{Node: TONNode{Address: "https://node-ton.dv.net"}}.ConvertToSDKConfig(constants.ProcessingIdentity{ID: "id", Version: "v"})
	require.Equal(t, "id", node.Headers.Get(constants.ProcessingIDParamName.String()))
}
