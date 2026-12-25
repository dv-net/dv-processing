package evm

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

// newTestNode serves eth_estimateGas and eth_getCode with fixed answers.
func newTestNode(t *testing.T, estimatedGas uint64, code string) string {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		var result string
		switch req.Method {
		case "eth_estimateGas":
			result = fmt.Sprintf("0x%x", estimatedGas)
		case "eth_getCode":
			result = code
		default:
			http.Error(w, "unexpected method "+req.Method, http.StatusBadRequest)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%q}`, req.ID, result)
	}))
	t.Cleanup(srv.Close)

	return srv.URL
}

func TestEstimateNativeAssetGas(t *testing.T) {
	const (
		noCode        = "0x"
		delegatedCode = "0xef01001111111111111111111111111111111111111111"
	)

	tests := []struct {
		name       string
		blockchain wconstants.BlockchainType
		estimated  uint64
		code       string
		expected   int64
		wantErr    bool
	}{
		{"existing address", wconstants.BlockchainTypeEthereum, 21_000, noCode, 21_000, false},
		{"new address after Glamsterdam is not padded", wconstants.BlockchainTypeEthereum, 204_600, noCode, 204_600, false},
		{"recipient with code is padded", wconstants.BlockchainTypeEthereum, 24_000, delegatedCode, 36_000, false},
		{"recipient with code that writes a new slot", wconstants.BlockchainTypeEthereum, 130_000, delegatedCode, 195_000, false},
		{"exactly the cap", wconstants.BlockchainTypeEthereum, MaxGasLimit, noCode, MaxGasLimit, false},
		{"above the cap", wconstants.BlockchainTypeEthereum, MaxGasLimit + 1, noCode, 0, true},
		{"above the cap with the buffer", wconstants.BlockchainTypeEthereum, 400_000, delegatedCode, 0, true},
		{"arbitrum base limit", wconstants.BlockchainTypeArbitrum, 22_000, noCode, 38_000, false},
		{"arbitrum above base limit", wconstants.BlockchainTypeArbitrum, 45_000, noCode, 45_000, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := NewEVM(t.Context(), Config{
				NodeAddr:   newTestNode(t, tt.estimated, tt.code),
				Blockchain: tt.blockchain,
			})
			require.NoError(t, err)

			got, err := s.estimateNativeAssetGas(
				t.Context(),
				"0x1111111111111111111111111111111111111111",
				"0x2222222222222222222222222222222222222222",
				decimal.NewFromFloat(0.01),
			)
			if tt.wantErr {
				require.ErrorContains(t, err, "exceeds max")
				return
			}
			require.NoError(t, err)
			require.Equal(t, decimal.NewFromInt(tt.expected).String(), got.String())
		})
	}
}
