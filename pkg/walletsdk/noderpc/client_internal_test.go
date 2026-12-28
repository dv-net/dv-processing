package noderpc

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func newTestClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := New(Config{Host: strings.TrimPrefix(srv.URL, "http://"), DisableTLS: true, User: "u", Pass: "p", Headers: map[string]string{"X-Id": "42"}})
	require.NoError(t, err)
	return c
}

func respond(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func TestNewValidatesHost(t *testing.T) {
	for _, host := range []string{"", "https://node:443", "node/path", ":443", "user@node"} {
		_, err := New(Config{Host: host})
		require.Error(t, err, host)
	}
	for _, host := range []string{"node", "node:443", "127.0.0.1:8332", "[::1]:8332"} {
		_, err := New(Config{Host: host})
		require.NoError(t, err, host)
	}
}

func TestRequests(t *testing.T) {
	results := map[string]string{
		"estimatesmartfee":   `{"feerate":0.00001227,"blocks":3}`,
		"estimatefee":        `1e-05`,
		"getnetworkinfo":     `{"relayfee":0.00001000}`,
		"getmempoolinfo":     `{"mempoolminfee":0.00002000}`,
		"getrawtransaction":  `"0aff"`,
		"sendrawtransaction": `"txid"`,
	}
	params := map[string]string{
		"estimatesmartfee": `[3]`, "estimatefee": `[]`, "getnetworkinfo": `[]`, "getmempoolinfo": `[]`,
		"getrawtransaction": `["aa"]`, "sendrawtransaction": `["0aff"]`,
	}
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		user, pass, _ := r.BasicAuth()
		if json.NewDecoder(r.Body).Decode(&req) != nil || user != "u" || pass != "p" ||
			r.Header.Get("X-Id") != "42" || string(req.Params) != params[req.Method] {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		_, _ = io.WriteString(w, `{"result":`+results[req.Method]+`,"error":null,"id":1}`)
	})

	fee, err := c.EstimateSmartFee(t.Context(), 3)
	require.NoError(t, err)
	require.Equal(t, "0.00001227", fee.String())

	fee, err = c.EstimateFee(t.Context())
	require.NoError(t, err)
	require.Equal(t, "0.00001", fee.String())

	fee, err = c.MinRelayFee(t.Context())
	require.NoError(t, err)
	require.Equal(t, "0.00002", fee.String())

	raw, err := c.GetRawTransaction(t.Context(), "aa")
	require.NoError(t, err)
	require.Equal(t, []byte{0x0a, 0xff}, raw)

	require.NoError(t, c.SendRawTransaction(t.Context(), raw))
}

func TestNoFeeEstimate(t *testing.T) {
	for _, body := range []string{`{"result":{"errors":["Insufficient data"],"blocks":3}}`, `{"result":{"feerate":-1,"blocks":3}}`} {
		fee, err := newTestClient(t, respond(http.StatusOK, body)).EstimateSmartFee(t.Context(), 3)
		require.NoError(t, err)
		require.True(t, fee.IsZero())
	}
}

// Only an answer of the node itself may be taken as a refusal of the transaction.
func TestSendRawTransactionErrors(t *testing.T) {
	err := newTestClient(t, respond(http.StatusInternalServerError,
		`{"result":null,"error":{"code":-26,"message":"min relay fee not met"},"id":1}`)).SendRawTransaction(t.Context(), []byte{1})
	var rpcErr *RPCError
	require.ErrorAs(t, err, &rpcErr)
	require.Equal(t, -26, rpcErr.Code)
	require.Equal(t, "min relay fee not met", rpcErr.Message)

	for name, h := range map[string]http.HandlerFunc{
		"unauthorized": respond(http.StatusUnauthorized, ""),
		"proxy page":   respond(http.StatusBadGateway, "<html>bad gateway</html>"),
		"proxy json":   respond(http.StatusBadGateway, `{"error":"bad gateway"}`),
		"empty json":   respond(http.StatusOK, `{}`),
		"null result":  respond(http.StatusOK, `{"result":null,"error":null}`),
	} {
		t.Run(name, func(t *testing.T) {
			err := newTestClient(t, h).SendRawTransaction(t.Context(), []byte{1})
			require.Error(t, err)
			require.False(t, errors.As(err, new(*RPCError)))
		})
	}
}

func TestSendRawTransactionTimeoutIsNotRefusal(t *testing.T) {
	stop := make(chan struct{})
	c := newTestClient(t, func(http.ResponseWriter, *http.Request) { <-stop })
	defer close(stop)

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	err := c.SendRawTransaction(ctx, []byte{1})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.False(t, errors.As(err, new(*RPCError)))
}

func TestRetriesOnlyConnectionErrors(t *testing.T) {
	var calls atomic.Int32
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			panic(http.ErrAbortHandler) // closes the connection without a response
		}
		_, _ = io.WriteString(w, `{"result":"txid"}`)
	})
	require.NoError(t, c.SendRawTransaction(t.Context(), []byte{1}))
	require.EqualValues(t, 2, calls.Load())

	calls.Store(0)
	c = newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	})
	require.Error(t, c.SendRawTransaction(t.Context(), []byte{1}))
	require.EqualValues(t, 1, calls.Load())
}

// The host name must reach the dialer on every request: this is where it is resolved.
func TestHostIsResolvedOnEveryRequest(t *testing.T) {
	ok := respond(http.StatusOK, `{"result":0.1}`)
	first, second := httptest.NewServer(ok), httptest.NewServer(ok)
	defer second.Close()

	c, err := New(Config{Host: "node.test:8332", DisableTLS: true})
	require.NoError(t, err)

	target := first.Listener.Addr().String()
	var dialed []string
	c.http.Transport.(*http.Transport).DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialed = append(dialed, addr)
		return new(net.Dialer).DialContext(ctx, network, target)
	}

	_, err = c.EstimateFee(t.Context())
	require.NoError(t, err)

	// the name points to another address now, the old one does not work
	first.Close()
	target = second.Listener.Addr().String()
	_, err = c.EstimateFee(t.Context())
	require.NoError(t, err)
	require.Equal(t, []string{"node.test:8332", "node.test:8332"}, dialed)
}

func TestHangingRequestDoesNotBlockOthers(t *testing.T) {
	stop, hanging := make(chan struct{}), make(chan struct{})
	var once sync.Once
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "sendrawtransaction") {
			once.Do(func() { close(hanging) })
			<-stop
			return
		}
		_, _ = io.WriteString(w, `{"result":0.1}`)
	})
	defer close(stop)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = c.SendRawTransaction(ctx, []byte{1}) }()
	<-hanging

	ctx2, cancel2 := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel2()
	_, err := c.EstimateFee(ctx2)
	require.NoError(t, err)
}
