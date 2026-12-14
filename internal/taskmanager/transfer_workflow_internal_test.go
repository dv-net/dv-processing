package taskmanager

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSignerRetryDelay(t *testing.T) {
	want := []time.Duration{15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 5 * time.Minute, 5 * time.Minute}
	for i, d := range want {
		require.Equal(t, d, signerRetryDelay(i+1), "attempt %d", i+1)
	}
	require.Equal(t, 5*time.Minute, signerRetryDelay(1000))
	require.Equal(t, 15*time.Second, signerRetryDelay(0))
}
