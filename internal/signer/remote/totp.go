package remote

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	"connectrpc.com/connect"
	signerv1 "github.com/dv-net/dv-signer/api/signer/v1"
	"github.com/google/uuid"

	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/signer/signerpb"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

// SecondFactor implements signer.Signer: the TOTP of the owner's dv-signer key.
func (s *Signer) SecondFactor(ctx context.Context, ownerID uuid.UUID) (signer.SecondFactor, error) {
	keyID, err := s.keyID(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	return &secondFactor{s: s, keyID: keyID}, nil
}

type secondFactor struct {
	s     *Signer
	keyID string
}

func (f *secondFactor) Status(ctx context.Context) (signer.TOTPStatus, error) {
	ctx, cancel := f.s.call(ctx)
	defer cancel()

	resp, err := f.s.client.GetTOTPStatus(ctx, connect.NewRequest(&signerv1.GetTOTPStatusRequest{KeyId: f.keyID}))
	if err != nil {
		return signer.TOTPStatus{}, wrapError("get totp status", err)
	}

	var st signer.TOTPStatus
	switch resp.Msg.GetState() {
	case signerv1.TOTPState_TOTP_STATE_NONE:
		st.State = signer.TOTPNone
	case signerv1.TOTPState_TOTP_STATE_PENDING:
		st.State = signer.TOTPPending
	case signerv1.TOTPState_TOTP_STATE_CONFIRMED:
		st.State = signer.TOTPConfirmed
	default:
		return signer.TOTPStatus{}, fmt.Errorf("get totp status: unknown state %s", resp.Msg.GetState())
	}
	if resp.Msg.GetLockedUntil() != nil {
		st.LockedUntil = resp.Msg.GetLockedUntil().AsTime()
	}
	return st, nil
}

func (f *secondFactor) Enroll(ctx context.Context, account string) (string, error) {
	ctx, cancel := f.s.call(ctx)
	defer cancel()

	resp, err := f.s.client.EnrollTOTP(ctx, connect.NewRequest(&signerv1.EnrollTOTPRequest{KeyId: f.keyID, AccountName: account}))
	if err != nil {
		return "", wrapError("enroll totp", err)
	}
	uri := resp.Msg.GetOtpauthUri()
	defer clear(uri)

	u, err := url.Parse(string(uri))
	if err != nil || u.Scheme != "otpauth" {
		return "", errors.New("enroll totp: malformed otpauth uri")
	}
	secret := u.Query().Get("secret")
	if secret == "" {
		return "", errors.New("enroll totp: no secret in the otpauth uri")
	}
	return secret, nil
}

func (f *secondFactor) Confirm(ctx context.Context, code string) error {
	ctx, cancel := f.s.call(ctx)
	defer cancel()

	_, err := f.s.client.ConfirmTOTP(ctx, connect.NewRequest(&signerv1.ConfirmTOTPRequest{KeyId: f.keyID, TotpCode: []byte(code)}))
	if err != nil {
		return wrapError("confirm totp", err)
	}
	return nil
}

func (f *secondFactor) Verify(ctx context.Context, code string) error {
	ctx, cancel := f.s.call(ctx)
	defer cancel()

	_, err := f.s.client.VerifyTOTP(ctx, connect.NewRequest(&signerv1.VerifyTOTPRequest{KeyId: f.keyID, TotpCode: []byte(code)}))
	if err != nil {
		return wrapError("verify totp", err)
	}
	return nil
}

func (f *secondFactor) ApproveWithdrawal(ctx context.Context, w signer.Withdrawal) (time.Time, error) {
	if w.Amount == nil || w.Amount.Sign() <= 0 {
		return time.Time{}, errors.New("approve withdrawal: amount must be positive")
	}
	amount := w.Amount.Bytes()
	if len(amount) > 32 {
		return time.Time{}, errors.New("approve withdrawal: amount exceeds 256 bits")
	}

	chain, err := signerpb.BlockchainChain(w.Blockchain)
	if err != nil {
		return time.Time{}, fmt.Errorf("approve withdrawal: %w", err)
	}
	from := w.From
	from.Blockchain = w.Blockchain
	derivation, err := signerpb.Derivation(&from)
	if err != nil {
		return time.Time{}, fmt.Errorf("approve withdrawal: %w", err)
	}

	req := &signerv1.ApproveWithdrawalRequest{
		KeyId:       f.keyID,
		RequestId:   w.RequestID,
		Chain:       chain,
		From:        derivation,
		Destination: w.Destination,
		Token:       w.Token,
		Amount:      amount,
		TotpCode:    []byte(w.Code),
	}
	if w.Blockchain.IsEVM() {
		chainID, ok := f.s.evmChainIDs[w.Blockchain]
		if !ok {
			return time.Time{}, fmt.Errorf("approve withdrawal: no chain id of %s: the blockchain is not enabled", w.Blockchain)
		}
		req.EvmChainId = chainID
	}
	ctx, cancel := f.s.call(ctx)
	defer cancel()

	resp, err := f.s.client.ApproveWithdrawal(ctx, connect.NewRequest(req))
	if err != nil {
		return time.Time{}, wrapError("approve withdrawal", err)
	}
	return resp.Msg.GetExpiresAt().AsTime(), nil
}

func (f *secondFactor) AttestColdWallets(ctx context.Context, blockchain wconstants.BlockchainType, addresses []string, code string) (*signer.ColdList, error) {
	chain, err := signerpb.BlockchainChain(blockchain)
	if err != nil {
		return nil, fmt.Errorf("attest cold wallets: %w", err)
	}

	ctx, cancel := f.s.call(ctx)
	defer cancel()

	resp, err := f.s.client.AttestColdWallets(ctx, connect.NewRequest(&signerv1.AttestColdWalletsRequest{
		KeyId: f.keyID, Chain: chain, Addresses: addresses, TotpCode: []byte(code),
	}))
	if err != nil {
		return nil, wrapError("attest cold wallets", err)
	}

	cl := resp.Msg.GetColdList()
	if cl.GetKeyId() != f.keyID || cl.GetChain() != chain {
		return nil, errors.New("attest cold wallets: dv-signer returned a list of another key or chain")
	}
	return signerpb.ColdList(f.s.identity, signer.ColdListChain(blockchain), cl)
}
