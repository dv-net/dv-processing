package transfers

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/rpccode"
)

type readySigner struct {
	signer.Signer
	err error
}

func (s readySigner) Ready(context.Context, uuid.UUID) error { return s.err }

func TestCheckSigner(t *testing.T) {
	cases := map[string]struct {
		err  error
		code rpccode.RPCCode
		ok   bool
	}{
		"ready":        {nil, 0, false},
		"locked":       {fmt.Errorf("%w (VAULT_STATE_LOCKED)", signer.ErrLocked), rpccode.RPCCodeSignerLocked, true},
		"unreachable":  {fmt.Errorf("signer status: %w: dial tcp: connection refused", signer.ErrUnavailable), rpccode.RPCCodeSignerUnavailable, true},
		"not migrated": {signer.ErrNoKey, rpccode.RPCCodeOwnerMigrating, true},
		"other":        {errors.New("owner lookup failed"), 0, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s := &Service{signer: readySigner{err: c.err}}
			err := s.checkSigner(context.Background(), uuid.New())
			if c.err == nil {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			rpcErr, ok := rpccode.IsRPCError(err)
			require.Equal(t, c.ok, ok)
			if ok {
				require.Equal(t, c.code, rpcErr.Code)
			}
		})
	}
}
