package transfers

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCreateTransferRequestOmitsAccessToken(t *testing.T) {
	const secret = "cloud-access-token"
	req := CreateTransferRequest{
		RequestID:   "request-1",
		TOTP:        "123456",
		AccessToken: secret,
	}

	raw, err := json.Marshal(req)
	require.NoError(t, err)
	require.NotContains(t, string(raw), secret)
	require.NotContains(t, string(raw), "123456")
	require.NotContains(t, string(raw), "access_token")
	require.NotContains(t, string(raw), "AccessToken")
}
