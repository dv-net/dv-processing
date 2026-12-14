package clients

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateCallbackURL(t *testing.T) {
	for name, tc := range map[string]struct {
		url  string
		want bool
	}{
		"https":          {"https://example.com/callback", true},
		"http with port": {"http://127.0.0.1:8080/callback", true},
		"empty":          {"", false},
		"no scheme":      {"example.com/callback", false},
		"other scheme":   {"ftp://example.com/callback", false},
		"no host":        {"https:///callback", false},
		"malformed":      {"http://exa mple.com", false},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, tc.want, validateCallbackURL(tc.url))
		})
	}
}
