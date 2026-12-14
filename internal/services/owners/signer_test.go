package owners_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dv-net/dv-processing/internal/services/owners"
	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/rpccode"
)

func TestTOTPError(t *testing.T) {
	policy := func(rule string) error {
		return fmt.Errorf("signer verify totp: %w", &signer.PolicyError{Rule: rule, Detail: "d"})
	}
	other := errors.New("boom")

	cases := []struct {
		name string
		err  error
		code rpccode.RPCCode
		is   error
	}{
		{"wrong code", policy(signer.TOTPInvalid), rpccode.RPCCodeTwoFactorInvalid, nil},
		{"reused code", policy(signer.TOTPReplayed), rpccode.RPCCodeTwoFactorInvalid, nil},
		{"lockout", policy(signer.TOTPLocked), rpccode.RPCCodeTwoFactorLocked, nil},
		{"not confirmed", policy(signer.TOTPNotConfirmed), 0, owners.ErrTwoFactorDisabled},
		{"not enrolled", policy(signer.TOTPNotEnrolled), 0, owners.ErrTwoFactorDisabled},
		{"vault locked", fmt.Errorf("x: %w", signer.ErrLocked), rpccode.RPCCodeSignerLocked, signer.ErrUnavailable},
		{"unreachable", fmt.Errorf("x: %w", signer.ErrUnavailable), rpccode.RPCCodeSignerUnavailable, signer.ErrUnavailable},
		{"other policy rule", policy("withdrawal.mismatch"), 0, signer.ErrPolicyDenied},
		{"other", other, 0, other},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := owners.TOTPError(tc.err)
			rpcErr, ok := rpccode.IsRPCError(err)
			if tc.code == 0 {
				require.False(t, ok, "%v", err)
			} else {
				require.True(t, ok, "%v", err)
				require.Equal(t, tc.code, rpcErr.Code)
			}
			if tc.is != nil {
				require.ErrorIs(t, err, tc.is)
			}
		})
	}
	require.NoError(t, owners.TOTPError(nil))
}
