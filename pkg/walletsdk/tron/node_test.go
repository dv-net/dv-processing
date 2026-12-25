package tron_test

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dv-net/dv-processing/pkg/testutils"
	"github.com/dv-net/dv-processing/pkg/walletsdk/tron"
)

// envNodeAddr is the gRPC address (host:port, no TLS) of a live Tron node. The tests
// that need a node are skipped without it.
const envNodeAddr = "DV_TRON_E2E_ADDR"

// nodeAddr returns the address of the live node or skips the test.
func nodeAddr(t *testing.T) string {
	t.Helper()

	addr := os.Getenv(envNodeAddr)
	if addr == "" {
		t.Skip(envNodeAddr + " is not set")
	}
	return addr
}

// startNodeSDK returns the SDK connected to the live node or skips the test.
func startNodeSDK(t *testing.T) *tron.Tron {
	t.Helper()

	tr, err := newTronSDK(nodeAddr(t))
	require.NoError(t, err)

	ctx := testutils.GetContext()
	require.NoError(t, tr.Start(ctx))
	t.Cleanup(func() { _ = tr.Stop(ctx) })

	return tr
}
