package owners

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/store/storecmn"
	"github.com/dv-net/dv-processing/rpccode"
)

// The owner's TOTP is kept and checked by dv-signer: processing never sees the secret
// after enrollment. The otp_* columns of owners are not used any more.

// ConfirmTwoFactorAuth confirms two-factor authentication for the owner.
func (s *Service) ConfirmTwoFactorAuth(ctx context.Context, ownerID uuid.UUID, otp string) error {
	if ownerID == uuid.Nil {
		return storecmn.ErrEmptyID
	}
	if otp == "" {
		return storecmn.ErrEmptyOTP
	}

	sf, err := s.secondFactor(ctx, ownerID)
	if err != nil {
		return err
	}
	if err := sf.Confirm(ctx, otp); err != nil {
		return fmt.Errorf("confirm totp in dv-signer: %w", TOTPError(err))
	}
	return nil
}

// DisableTwoFactorAuth is refused: a compromised processing must not be able to switch
// off the second factor. It is reset only on the signer host (dv-signer admin reset-totp).
func (s *Service) DisableTwoFactorAuth(_ context.Context, ownerID uuid.UUID, otpKey string) error {
	if ownerID == uuid.Nil {
		return storecmn.ErrEmptyID
	}
	if otpKey == "" {
		return storecmn.ErrEmptyOTP
	}
	return rpccode.GetErrorByCode(rpccode.RPCCodeTwoFactorInSigner)
}

type GetTwoFactorAuthDataResponse struct {
	Secret      *string
	IsConfirmed bool
}

// GetTwoFactorAuthData returns the TOTP state from dv-signer and, until it is confirmed,
// the pending secret (the same one on every call).
func (s *Service) GetTwoFactorAuthData(ctx context.Context, ownerID uuid.UUID) (*GetTwoFactorAuthDataResponse, error) {
	if ownerID == uuid.Nil {
		return nil, storecmn.ErrEmptyID
	}

	sf, err := s.secondFactor(ctx, ownerID)
	if err != nil {
		return nil, err
	}

	st, err := sf.Status(ctx)
	if err != nil {
		return nil, fmt.Errorf("get totp status from dv-signer: %w", TOTPError(err))
	}
	if st.State == signer.TOTPConfirmed {
		return &GetTwoFactorAuthDataResponse{IsConfirmed: true}, nil
	}

	secret, err := sf.Enroll(ctx, ownerID.String())
	if err != nil {
		return nil, fmt.Errorf("enroll totp in dv-signer: %w", TOTPError(err))
	}
	return &GetTwoFactorAuthDataResponse{Secret: &secret}, nil
}

// ValidateTwoFactorToken checks a code in dv-signer for an action outside it (merchant
// settings, address book). The code is not consumed.
func (s *Service) ValidateTwoFactorToken(ctx context.Context, ownerID uuid.UUID, token string) error {
	if ownerID == uuid.Nil {
		return storecmn.ErrEmptyID
	}
	if token == "" {
		return storecmn.ErrEmptyOTP
	}

	sf, err := s.secondFactor(ctx, ownerID)
	if err != nil {
		return err
	}
	if err := sf.Verify(ctx, token); err != nil {
		return fmt.Errorf("verify totp in dv-signer: %w", TOTPError(err))
	}
	return nil
}
