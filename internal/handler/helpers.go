package handler

import (
	"context"
	"errors"
	"net/http"

	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/rpccode"

	"connectrpc.com/connect"

	"github.com/dv-net/dv-processing/internal/constants"
	"github.com/dv-net/dv-processing/internal/interceptors"
	"github.com/google/uuid"

	connectcors "connectrpc.com/cors"
	"github.com/rs/cors"
)

func WithCORS(connectHandler http.Handler) http.Handler {
	c := cors.New(cors.Options{
		AllowedOrigins: []string{"*"},
		AllowedMethods: connectcors.AllowedMethods(),
		AllowedHeaders: connectcors.AllowedHeaders(),
		ExposedHeaders: connectcors.ExposedHeaders(),
		MaxAge:         7200, // 2 hours in seconds
	})
	return c.Handler(connectHandler)
}

func WithClientContext[T any](ctx context.Context, request connect.Request[T]) context.Context {
	clientID, err := uuid.Parse(request.Header().Get(interceptors.ClientIDHeaderName))
	if err != nil {
		return ctx
	}

	return constants.WithClientContext(ctx, clientID)
}

// internalError returns Unavailable when dv-signer is locked or unreachable (the client
// may retry later) and Internal otherwise.
func internalError(err error) *connect.Error {
	if errors.Is(err, signer.ErrUnavailable) {
		return connect.NewError(connect.CodeUnavailable, err)
	}
	return connect.NewError(connect.CodeInternal, err)
}

// serviceError returns err with code and its rpc code in the "rpc-code" header; a locked
// or unreachable dv-signer is Unavailable.
func serviceError(code connect.Code, err error) error {
	if errors.Is(err, signer.ErrUnavailable) {
		code = connect.CodeUnavailable
	}
	_, connectErr := rpccode.NewConnectError(code, err)
	return connectErr
}
