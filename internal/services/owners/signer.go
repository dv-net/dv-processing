package owners

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/rpccode"
)

// ErrNotInSigner: the owner has no dv-signer key (created before dv-signer and not
// migrated yet), so nothing can sign for it or check its TOTP. Processing migrates it at
// start: rpc code 3008, retry later.
var ErrNotInSigner = fmt.Errorf("%w: the owner has no dv-signer key yet", rpccode.GetErrorByCode(rpccode.RPCCodeOwnerMigrating))

// secondFactor returns the owner's TOTP in dv-signer.
func (s *Service) secondFactor(ctx context.Context, ownerID uuid.UUID) (signer.SecondFactor, error) {
	sf, err := s.signer.SecondFactor(ctx, ownerID)
	if errors.Is(err, signer.ErrNoKey) {
		return nil, ErrNotInSigner
	}
	if err != nil {
		return nil, fmt.Errorf("signer of owner: %w", err)
	}
	return sf, nil
}

// TOTPError maps a TOTP refusal of dv-signer to the rpc codes of processing: a wrong or
// reused code - RPCCodeTwoFactorInvalid, lockout - RPCCodeTwoFactorLocked, a locked or
// unreachable signer - RPCCodeSignerLocked / RPCCodeSignerUnavailable. Other errors are
// returned as they are.
func TOTPError(err error) error {
	if err == nil {
		return nil
	}

	var pe *signer.PolicyError
	switch {
	case errors.As(err, &pe):
		switch pe.Rule {
		case signer.TOTPInvalid, signer.TOTPReplayed:
			return fmt.Errorf("%w: %s", rpccode.GetErrorByCode(rpccode.RPCCodeTwoFactorInvalid), pe.Detail)
		case signer.TOTPLocked:
			return fmt.Errorf("%w: %s", rpccode.GetErrorByCode(rpccode.RPCCodeTwoFactorLocked), pe.Detail)
		case signer.TOTPNotEnrolled, signer.TOTPNotConfirmed:
			return ErrTwoFactorDisabled
		}
	case errors.Is(err, signer.ErrNoKey):
		return fmt.Errorf("%w: %w", ErrNotInSigner, err)
	case errors.Is(err, signer.ErrLocked):
		return fmt.Errorf("%w: %w", rpccode.GetErrorByCode(rpccode.RPCCodeSignerLocked), err)
	case errors.Is(err, signer.ErrUnavailable):
		return fmt.Errorf("%w: %w", rpccode.GetErrorByCode(rpccode.RPCCodeSignerUnavailable), err)
	}
	return err
}
