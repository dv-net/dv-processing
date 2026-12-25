package tron_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestChainParams(t *testing.T) {
	tr := startNodeSDK(t)
	ctx := context.Background()

	chainParams, err := tr.ChainParams(ctx)
	require.NoError(t, err)

	fmt.Printf("ChainParams: %+v\n", chainParams)
}
