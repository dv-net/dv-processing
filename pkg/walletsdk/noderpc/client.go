// Package noderpc is a JSON-RPC client of bitcoind-like nodes.
//
// It replaces rpcclient of btcd, ltcd and bchd. The btcd one resolves the address of the node
// only once, when it is created, and keeps using that IP until the restart. It also sends
// requests one by one, so one hanging request holds all the others; the ltcd and bchd ones
// have no request timeout at all.
package noderpc

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/shopspring/decimal"
)

const (
	dialTimeout = 5 * time.Second
	// requestTimeout limits one attempt of a request that only reads data
	requestTimeout = 10 * time.Second
	// sendTimeout limits one attempt to send a transaction, the node validates it before the answer
	sendTimeout = time.Minute

	maxAttempts   = 10
	retryInterval = 500 * time.Millisecond

	maxResponseBytes = 64 << 20
)

// ErrCodeTxAlreadyInChain is returned by sendrawtransaction when the transaction is already in a block.
const ErrCodeTxAlreadyInChain = -27

// RPCError is an error returned by the node itself: the request was received and refused.
// Any other error (timeout, connection, unexpected response) does not tell whether
// the node has processed the request.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("%d: %s", e.Code, e.Message) }

// Config of the client.
type Config struct {
	// Host is host:port of the node, the port is optional.
	Host       string
	DisableTLS bool
	User       string
	Pass       string
	// Headers are added to every request.
	Headers map[string]string
}

// Client is safe for concurrent use, requests do not wait for each other.
type Client struct {
	url    string
	conf   Config
	http   *http.Client
	lastID atomic.Uint64
}

// New creates the client. It does not connect to the node.
func New(conf Config) (*Client, error) {
	if conf.Host == "" {
		return nil, errors.New("node address must not be empty")
	}

	scheme := "https"
	if conf.DisableTLS {
		scheme = "http"
	}

	u, err := url.Parse(scheme + "://" + conf.Host)
	if err != nil {
		return nil, fmt.Errorf("parse node address: %w", err)
	}
	if u.Hostname() == "" || u.Host != conf.Host {
		return nil, fmt.Errorf("node address %q must look like host:port", conf.Host)
	}

	return &Client{
		url:  u.String(),
		conf: conf,
		http: &http.Client{
			Transport: &http.Transport{
				// the host name is resolved on every connection and every request opens a new one,
				// so neither an outdated IP nor a dead connection can be reused
				DialContext:         (&net.Dialer{Timeout: dialTimeout}).DialContext,
				TLSHandshakeTimeout: dialTimeout,
				DisableKeepAlives:   true,
			},
		},
	}, nil
}

// EstimateSmartFee returns the fee rate in coins per kilobyte for the confirmation within
// confTarget blocks. Returns zero if the node has no estimate.
func (c *Client) EstimateSmartFee(ctx context.Context, confTarget int) (decimal.Decimal, error) {
	var res struct {
		FeeRate decimal.NullDecimal `json:"feerate"` //nolint:tagliatelle // node rpc field name
	}
	if err := c.call(ctx, requestTimeout, "estimatesmartfee", []any{confTarget}, &res); err != nil {
		return decimal.Zero, err
	}
	return positiveOrZero(res.FeeRate.Decimal), nil
}

// EstimateFee returns the fee rate in coins per kilobyte, for nodes without estimatesmartfee
// (Bitcoin Cash Node). Returns zero if the node has no estimate.
func (c *Client) EstimateFee(ctx context.Context) (decimal.Decimal, error) {
	var feeRate decimal.Decimal
	if err := c.call(ctx, requestTimeout, "estimatefee", nil, &feeRate); err != nil {
		return decimal.Zero, err
	}
	return positiveOrZero(feeRate), nil
}

// MinRelayFee returns the lowest fee rate in coins per kilobyte the node accepts into its mempool:
// the larger of the node relay fee and the current mempool minimum fee.
func (c *Client) MinRelayFee(ctx context.Context) (decimal.Decimal, error) {
	var networkInfo struct {
		RelayFee decimal.Decimal `json:"relayfee"` //nolint:tagliatelle // node rpc field name
	}
	if err := c.call(ctx, requestTimeout, "getnetworkinfo", nil, &networkInfo); err != nil {
		return decimal.Zero, err
	}

	var mempoolInfo struct {
		MempoolMinFee decimal.Decimal `json:"mempoolminfee"` //nolint:tagliatelle // node rpc field name
	}
	if err := c.call(ctx, requestTimeout, "getmempoolinfo", nil, &mempoolInfo); err != nil {
		return decimal.Zero, err
	}

	return decimal.Max(networkInfo.RelayFee, mempoolInfo.MempoolMinFee), nil
}

// GetRawTransaction returns the serialized transaction.
func (c *Client) GetRawTransaction(ctx context.Context, txid string) ([]byte, error) {
	var txHex string
	if err := c.call(ctx, requestTimeout, "getrawtransaction", []any{txid}, &txHex); err != nil {
		return nil, err
	}

	raw, err := hex.DecodeString(txHex)
	if err != nil {
		return nil, fmt.Errorf("decode getrawtransaction result: %w", err)
	}
	return raw, nil
}

// SendRawTransaction sends the serialized transaction to the network.
//
// The transaction is refused by the node only if the error is *RPCError. After any other
// error the transaction may be in the network.
//
// The fee limit argument is not sent: its type depends on the node version (allowhighfees or
// maxfeerate), and by default every node refuses absurdly high fees.
func (c *Client) SendRawTransaction(ctx context.Context, rawTx []byte) error {
	var txid string
	return c.call(ctx, sendTimeout, "sendrawtransaction", []any{hex.EncodeToString(rawTx)}, &txid)
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      uint64 `json:"id"`
	Method  string `json:"method"`
	Params  []any  `json:"params"`
}

type rpcResponse struct {
	Result json.RawMessage `json:"result"`
	Error  *RPCError       `json:"error"`
}

// connError means that there is no complete response from the node.
type connError struct{ err error }

func (e *connError) Error() string { return e.err.Error() }
func (e *connError) Unwrap() error { return e.err }

// call sends the request and decodes the result into dst. The request is repeated while the node
// does not respond, up to maxAttempts times or until ctx is done. It is safe for
// sendrawtransaction too: a transaction sent twice is the same transaction.
func (c *Client) call(ctx context.Context, timeout time.Duration, method string, params []any, dst any) error {
	if params == nil {
		params = []any{}
	}

	body, err := json.Marshal(rpcRequest{JSONRPC: "1.0", ID: c.lastID.Add(1), Method: method, Params: params})
	if err != nil {
		return fmt.Errorf("%s: marshal request: %w", method, err)
	}

	for attempt := 1; ; attempt++ {
		result, err := c.do(ctx, timeout, body)
		if err == nil {
			if err := json.Unmarshal(result, dst); err != nil {
				return fmt.Errorf("%s: unmarshal result: %w", method, err)
			}
			return nil
		}

		var connErr *connError
		if !errors.As(err, &connErr) || attempt == maxAttempts || ctx.Err() != nil {
			return fmt.Errorf("%s: %w", method, err)
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: %w", method, err)
		case <-time.After(retryInterval * time.Duration(attempt)):
		}
	}
}

func (c *Client) do(ctx context.Context, timeout time.Duration, body []byte) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range c.conf.Headers {
		req.Header.Set(k, v)
	}
	req.SetBasicAuth(c.conf.User, c.conf.Pass)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, &connError{err}
	}
	defer func() { _ = resp.Body.Close() }()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, &connError{fmt.Errorf("read response: %w", err)}
	}

	// nodes return RPC errors with HTTP status 500 or 404, so the body is checked first
	var res rpcResponse
	if err := json.Unmarshal(data, &res); err != nil {
		return nil, fmt.Errorf("status code: %d, response: %q", resp.StatusCode, truncate(data))
	}
	if res.Error != nil {
		return nil, res.Error
	}
	if len(res.Result) == 0 || string(res.Result) == "null" {
		return nil, fmt.Errorf("status code: %d, no result in response: %q", resp.StatusCode, truncate(data))
	}

	return res.Result, nil
}

func positiveOrZero(d decimal.Decimal) decimal.Decimal {
	if d.IsPositive() {
		return d
	}
	return decimal.Zero
}

func truncate(data []byte) string {
	const limit = 512
	if len(data) > limit {
		return string(data[:limit]) + "..."
	}
	return string(data)
}
