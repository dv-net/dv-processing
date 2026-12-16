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
	"google.golang.org/protobuf/proto"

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

func (f *secondFactor) AttestColdWalletsBatch(ctx context.Context, lists []signer.ColdWallets, code string) ([]*signer.ColdList, error) {
	if len(lists) == 0 {
		return nil, errors.New("attest cold wallets: no lists")
	}
	if len(lists) == 1 {
		// the single-chain RPC works with every dv-signer version
		list, err := f.AttestColdWallets(ctx, lists[0].Blockchain, lists[0].Addresses, code)
		if err != nil {
			return nil, err
		}
		return []*signer.ColdList{list}, nil
	}

	req := &signerv1.AttestColdWalletsBatchRequest{KeyId: f.keyID, TotpCode: []byte(code)}
	for _, l := range lists {
		chain, err := signerpb.BlockchainChain(l.Blockchain)
		if err != nil {
			return nil, fmt.Errorf("attest cold wallets: %w", err)
		}
		item := &signerv1.ColdWallets{Chain: chain, Addresses: l.Addresses}
		if l.Current != nil {
			item.Current = new(signerv1.ColdWalletList)
			if err := proto.Unmarshal(l.Current, item.Current); err != nil {
				return nil, fmt.Errorf("attest cold wallets: decode the current %s list: %w", l.Blockchain, err)
			}
		}
		req.Lists = append(req.Lists, item)
	}

	ctx, cancel := f.s.call(ctx)
	defer cancel()

	resp, err := f.s.client.AttestColdWalletsBatch(ctx, connect.NewRequest(req))
	if connect.CodeOf(err) == connect.CodeUnimplemented {
		return nil, fmt.Errorf("attest cold wallets: %w", signer.ErrColdBatchUnsupported)
	}
	if err != nil {
		err = wrapError("attest cold wallets", err)
		var pe *signer.PolicyError
		if errors.As(err, &pe) && pe.Rule == signer.ColdListBatchAdds {
			return nil, fmt.Errorf("%w: %w", signer.ErrColdBatchAdds, err)
		}
		return nil, err
	}

	got := resp.Msg.GetColdLists()
	if len(got) != len(lists) {
		return nil, fmt.Errorf("attest cold wallets: dv-signer returned %d lists for %d", len(got), len(lists))
	}
	out := make([]*signer.ColdList, 0, len(got))
	for i, cl := range got {
		if cl.GetKeyId() != f.keyID || cl.GetChain() != req.Lists[i].GetChain() {
			return nil, errors.New("attest cold wallets: dv-signer returned a list of another key or chain")
		}
		list, err := signerpb.ColdList(f.s.identity, signer.ColdListChain(lists[i].Blockchain), cl)
		if err != nil {
			return nil, err
		}
		out = append(out, list)
	}
	return out, nil
}
