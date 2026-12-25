package ton

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

const (
	apiTimeout      = 15 * time.Second // of one attempt
	apiAttempts     = 3
	apiMaxBody      = 32 << 20
	apiMaxErrorText = 300
)

// apiRetryDelay is multiplied by the number of the failed attempt.
var apiRetryDelay = time.Second

// httpAPI calls TON HTTP API v2.
type httpAPI struct {
	address string
	headers http.Header
	client  *http.Client
}

func newHTTPAPI(conf NodeConfig) *httpAPI {
	return &httpAPI{
		address: strings.TrimRight(conf.Address, "/"),
		headers: conf.Headers,
		client: &http.Client{
			Timeout: apiTimeout,
			// a redirect would repeat a message
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// apiError is a failed request.
type apiError struct {
	// status is 0 if there is no response.
	status int
	// connected is false if the request has not been written: there was no connection.
	connected bool
	err       error
}

func (e *apiError) Error() string {
	if e.status == 0 {
		return e.err.Error()
	}
	return fmt.Sprintf("http status %d: %s", e.status, e.err)
}

func (e *apiError) Unwrap() error { return e.err }

// temporary tells whether the request may succeed if it is repeated.
func (e *apiError) temporary() bool {
	return e.status == 0 || e.status == http.StatusTooManyRequests || e.status >= http.StatusInternalServerError
}

// notDelivered tells whether the request has certainly not reached the network.
//
// A refusal of a message by the node (status 500) is not here on purpose: the api sends a
// message to several liteservers at once and answers with the first result, so another
// one may have accepted it.
func (e *apiError) notDelivered() bool {
	if e.status == 0 {
		return !e.connected
	}
	switch e.status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusMethodNotAllowed,
		http.StatusUnprocessableEntity, http.StatusTooManyRequests:
		return true
	}
	return false
}

func (a *httpAPI) get(ctx context.Context, method string, query url.Values, attempts int, result any) error {
	return a.read(ctx, http.MethodGet, method+"?"+query.Encode(), nil, attempts, result)
}

// post calls a method that changes nothing: it is repeated as get is.
func (a *httpAPI) post(ctx context.Context, method string, params, result any) error {
	body, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return a.read(ctx, http.MethodPost, method, body, apiAttempts, result)
}

func (a *httpAPI) read(ctx context.Context, httpMethod, path string, body []byte, attempts int, result any) error {
	return retry(ctx, attempts, (*apiError).temporary, func() *apiError {
		return a.do(ctx, httpMethod, path, body, result)
	})
}

// send sends a message. It is repeated only if it has not been delivered.
func (a *httpAPI) send(ctx context.Context, message []byte) error {
	body, err := json.Marshal(map[string]string{"boc": base64.StdEncoding.EncodeToString(message)})
	if err != nil {
		return err
	}
	err = retry(ctx, apiAttempts, func(e *apiError) bool { return e.notDelivered() && e.temporary() }, func() *apiError {
		return a.do(ctx, http.MethodPost, "sendBoc", body, nil)
	})
	if apiErr, ok := errors.AsType[*apiError](err); ok && apiErr.notDelivered() {
		return fmt.Errorf("%w: %w", ErrRejected, err)
	}
	return err
}

func retry(ctx context.Context, attempts int, again func(*apiError) bool, call func() *apiError) error {
	for attempt := 1; ; attempt++ {
		err := call()
		if err == nil {
			return nil
		}
		if attempt >= attempts || !again(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(apiRetryDelay * time.Duration(attempt)):
		}
	}
}

// do makes one request. A nil error means that the api has answered ok.
func (a *httpAPI) do(ctx context.Context, httpMethod, path string, body []byte, result any) *apiError {
	var connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }})

	req, err := http.NewRequestWithContext(ctx, httpMethod, a.address+"/"+path, bytes.NewReader(body))
	if err != nil {
		return &apiError{err: err}
	}
	for name, values := range a.headers {
		req.Header[name] = values
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := a.client.Do(req)
	if err != nil {
		return &apiError{connected: connected.Load(), err: err}
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, apiMaxBody))
	if err != nil {
		return &apiError{status: resp.StatusCode, connected: true, err: fmt.Errorf("read response: %w", err)}
	}
	var res struct {
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
		Error  string          `json:"error"`
	}
	fail := func(err error) *apiError { return &apiError{status: resp.StatusCode, connected: true, err: err} }
	if err := json.Unmarshal(data, &res); err != nil {
		// a proxy before the api answers with a text
		return fail(fmt.Errorf("unexpected response %q", truncate(string(data))))
	}
	if resp.StatusCode != http.StatusOK || !res.OK {
		return fail(errors.New(truncate(res.Error)))
	}
	if result == nil {
		return nil
	}
	if err := json.Unmarshal(res.Result, result); err != nil {
		return fail(fmt.Errorf("decode result: %w", err))
	}
	return nil
}

func truncate(s string) string {
	if len(s) > apiMaxErrorText {
		return s[:apiMaxErrorText] + "..."
	}
	return s
}
