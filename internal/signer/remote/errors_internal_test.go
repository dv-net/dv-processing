package remote

import (
	"context"
	"errors"
	"net"
	"testing"

	"connectrpc.com/connect"
	signerv1 "github.com/dv-net/dv-signer/api/signer/v1"
	"github.com/stretchr/testify/require"

	"github.com/dv-net/dv-processing/internal/signer"
)

func TestWrapError(t *testing.T) {
	policy := connect.NewError(connect.CodePermissionDenied, errors.New("withdrawal.not_approved"))
	detail, err := connect.NewErrorDetail(&signerv1.PolicyViolation{Rule: "withdrawal.not_approved", Detail: "no approval"})
	require.NoError(t, err)
	policy.AddDetail(detail)

	cases := map[string]struct {
		err         error
		unavailable bool
		denied      bool
	}{
		"policy violation":        {policy, false, true},
		"permission without rule": {connect.NewError(connect.CodePermissionDenied, errors.New("role")), false, false},
		"locked vault":            {connect.NewError(connect.CodeFailedPrecondition, errors.New("vault is locked")), true, false},
		"unavailable":             {connect.NewError(connect.CodeUnavailable, errors.New("down")), true, false},
		"deadline":                {connect.NewError(connect.CodeDeadlineExceeded, context.DeadlineExceeded), true, false},
		"rate limited":            {connect.NewError(connect.CodeResourceExhausted, errors.New("limit")), true, false},
		"network":                 {&net.OpError{Op: "dial", Err: errors.New("connection refused")}, true, false},
		"invalid argument":        {connect.NewError(connect.CodeInvalidArgument, errors.New("bad tx")), false, false},
		"internal":                {connect.NewError(connect.CodeInternal, errors.New("internal error")), false, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got := wrapError("sign evm", c.err)
			require.Equal(t, c.unavailable, errors.Is(got, signer.ErrUnavailable), "%v", got)
			require.Equal(t, c.denied, errors.Is(got, signer.ErrPolicyDenied), "%v", got)

			var pe *signer.PolicyError
			if c.denied {
				require.ErrorAs(t, got, &pe)
				require.Equal(t, "withdrawal.not_approved", pe.Rule)
				require.Equal(t, "no approval", pe.Detail)
			}
		})
	}
}
