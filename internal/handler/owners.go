package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/dv-net/dv-processing/rpccode"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	ownerv1 "github.com/dv-net/dv-processing/api/processing/owner/v1"
	"github.com/dv-net/dv-processing/api/processing/owner/v1/ownerv1connect"
	"github.com/dv-net/dv-processing/internal/services/baseservices"
	"github.com/dv-net/dv-processing/internal/services/owners"
	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/store/storecmn"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type ownersServer struct {
	bs baseservices.IBaseServices

	ownerv1connect.UnimplementedOwnerServiceHandler
}

func newOwnersServer(
	bs baseservices.IBaseServices,
) *ownersServer {
	return &ownersServer{
		bs: bs,
	}
}

func (s *ownersServer) Name() string { return "owners-server" }

func (s *ownersServer) RegisterHandler(opts ...connect.HandlerOption) (string, http.Handler) {
	return ownerv1connect.NewOwnerServiceHandler(s, opts...)
}

// PrepareCreate reserves an owner id and returns the import key of dv-signer for sealing
// the mnemonic of the new owner.
func (s *ownersServer) PrepareCreate(ctx context.Context, request *connect.Request[ownerv1.PrepareCreateRequest]) (*connect.Response[ownerv1.PrepareCreateResponse], error) {
	cid, err := uuid.Parse(request.Msg.GetClientId())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("client id: %w", err))
	}

	prepared, err := s.bs.Owners().PrepareCreate(ctx, owners.PrepareCreateParams{ClientID: cid, ExternalID: request.Msg.GetExternalId()})
	if err != nil {
		return nil, createOwnerError("prepare create owner", err)
	}

	ik := prepared.ImportKey
	return connect.NewResponse(&ownerv1.PrepareCreateResponse{
		OwnerId:            prepared.OwnerID.String(),
		ExpiresAt:          timestamppb.New(prepared.ExpiresAt),
		ImportKeyId:        ik.ID,
		ImportPublicKey:    ik.PublicKey,
		ImportKeyExpiresAt: timestamppb.New(ik.ExpiresAt),
		ImportKeySignature: ik.Signature,
		IdentityPublicKey:  ik.Identity,
	}), nil
}

func (s *ownersServer) Create(ctx context.Context, request *connect.Request[ownerv1.CreateRequest]) (*connect.Response[ownerv1.CreateResponse], error) {
	cid, err := uuid.Parse(request.Msg.GetClientId())
	if err != nil {
		err = fmt.Errorf("client id: %w", err)
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}

	params := owners.CreateParams{
		ClientID:   cid,
		ExternalID: request.Msg.GetExternalId(),
		Mnemonic:   request.Msg.GetMnemonic(),
	}
	if sm := request.Msg.GetSealedMnemonic(); sm != nil {
		if params.OwnerID, err = uuid.Parse(request.Msg.GetOwnerId()); err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("owner id: %w", err))
		}
		params.Mnemonic = ""
		params.Sealed = &signer.SealedMnemonic{
			ImportKeyID:     sm.GetImportKeyId(),
			EncapsulatedKey: sm.GetEncapsulatedKey(),
			Blob:            sm.GetSealedBlob(),
		}
	}

	owner, err := s.bs.Owners().Create(ctx, params)
	if err != nil {
		return nil, createOwnerError("create owner", err)
	}

	return connect.NewResponse(&ownerv1.CreateResponse{Id: owner.ID.String(), MasterFingerprint: owner.MasterFingerprint}), nil
}

// createOwnerError maps an error of PrepareCreate or Create to a connect code. A sealed
// mnemonic refused by dv-signer is InvalidArgument without the reason (dv-signer gives
// none either, the reason is in its audit log).
func createOwnerError(op string, err error) error {
	var ce *connect.Error
	switch {
	case errors.Is(err, owners.ErrClientNotFound), errors.Is(err, owners.ErrExternalIDExists),
		errors.Is(err, owners.ErrNoReservation), errors.Is(err, owners.ErrSealedMnemonic):
		return connect.NewError(connect.CodeInvalidArgument, err)
	case errors.Is(err, signer.ErrUnavailable):
		return connect.NewError(connect.CodeUnavailable, fmt.Errorf("%s: dv-signer is unavailable or the import key has expired, retry: %w", op, err))
	case errors.As(err, &ce) && ce.Code() == connect.CodeInvalidArgument:
		return connect.NewError(connect.CodeInvalidArgument, errors.New("dv-signer refused the sealed mnemonic"))
	default:
		return internalError(fmt.Errorf("%s: %w", op, err))
	}
}

// keysInSigner refuses key exports: the keys are in dv-signer and leave it only on the
// signer host (dv-signer admin export-mnemonic).
func keysInSigner() error {
	return serviceError(connect.CodeFailedPrecondition, rpccode.GetErrorByCode(rpccode.RPCCodeKeysInSigner))
}

func (s *ownersServer) GetSeeds(context.Context, *connect.Request[ownerv1.GetSeedsRequest]) (*connect.Response[ownerv1.GetSeedsResponse], error) {
	return nil, keysInSigner()
}

func (s *ownersServer) GetPrivateKeys(context.Context, *connect.Request[ownerv1.GetPrivateKeysRequest]) (*connect.Response[ownerv1.GetPrivateKeysResponse], error) {
	return nil, keysInSigner()
}

func (s *ownersServer) GetHotWalletKeys(context.Context, *connect.Request[ownerv1.GetHotWalletKeysRequest]) (*connect.Response[ownerv1.GetHotWalletKeysResponse], error) {
	return nil, keysInSigner()
}

// ConfirmTwoFactorAuth Confirm owner two auth
func (s *ownersServer) ConfirmTwoFactorAuth(
	ctx context.Context,
	request *connect.Request[ownerv1.ConfirmTwoFactorAuthRequest],
) (*connect.Response[ownerv1.ConfirmTwoFactorAuthResponse], error) {
	oid, err := uuid.Parse(request.Msg.GetOwnerId())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("owner id undefined: %w", err))
	}

	otp := request.Msg.GetTotp()
	if otp == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("otp undefined"))
	}

	if err := s.bs.Owners().ConfirmTwoFactorAuth(ctx, oid, otp); err != nil {
		return nil, serviceError(connect.CodeInternal, fmt.Errorf("confirm two factor auth: %w", err))
	}

	return connect.NewResponse(new(ownerv1.ConfirmTwoFactorAuthResponse)), nil
}

// DisableTwoFactorAuth disables owner two-factor auth, removing secret.
func (s *ownersServer) DisableTwoFactorAuth(
	ctx context.Context,
	request *connect.Request[ownerv1.DisableTwoFactorAuthRequest],
) (*connect.Response[ownerv1.DisableTwoFactorAuthResponse], error) {
	oid, err := uuid.Parse(request.Msg.GetOwnerId())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("owner id undefined: %w", err))
	}

	otp := request.Msg.GetTotp()
	if otp == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("otp undefined"))
	}

	if err := s.bs.Owners().DisableTwoFactorAuth(ctx, oid, otp); err != nil {
		return nil, serviceError(connect.CodeInternal, fmt.Errorf("disable two factor auth: %w", err))
	}

	return connect.NewResponse(new(ownerv1.DisableTwoFactorAuthResponse)), nil
}

// GetTwoFactorAuthData returns two-factor auth data for the owner.
func (s *ownersServer) GetTwoFactorAuthData(ctx context.Context, request *connect.Request[ownerv1.GetTwoFactorAuthDataRequest]) (*connect.Response[ownerv1.GetTwoFactorAuthDataResponse], error) {
	oid, err := uuid.Parse(request.Msg.GetOwnerId())
	if err != nil {
		err = fmt.Errorf("owner id undefined: %w", err)
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}

	data, err := s.bs.Owners().GetTwoFactorAuthData(ctx, oid)
	if err != nil {
		return nil, serviceError(connect.CodeInternal, err)
	}

	return connect.NewResponse(&ownerv1.GetTwoFactorAuthDataResponse{
		Secret:      data.Secret,
		IsConfirmed: data.IsConfirmed,
	}), nil
}

func (s *ownersServer) ValidateTwoFactorToken(
	ctx context.Context,
	request *connect.Request[ownerv1.ValidateTwoFactorTokenRequest],
) (*connect.Response[ownerv1.ValidateTwoFactorTokenResponse], error) {
	oid, err := uuid.Parse(request.Msg.GetOwnerId())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, storecmn.ErrEmptyID)
	}

	otp := request.Msg.GetTotp()
	if otp == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, storecmn.ErrEmptyOTP)
	}

	// TODO: Decide on returning either error/true or false/true
	if err := s.bs.Owners().ValidateTwoFactorToken(ctx, oid, otp); err != nil {
		return nil, serviceError(connect.CodeInvalidArgument, fmt.Errorf("validate two factor auth: %w", err))
	}

	return connect.NewResponse(new(ownerv1.ValidateTwoFactorTokenResponse)), nil
}
