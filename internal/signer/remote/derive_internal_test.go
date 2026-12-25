package remote

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"connectrpc.com/connect"
	signerv1 "github.com/dv-net/dv-signer/api/signer/v1"
	"github.com/dv-net/dv-signer/api/signer/v1/signerv1connect"
	"github.com/stretchr/testify/require"

	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

// fakeDeriver answers DeriveAddresses with the address "<key id>/<sequence>".
type fakeDeriver struct {
	signerv1connect.SignerServiceClient
	batches []int
	err     error
	mangle  func([]*signerv1.DerivedAddress) []*signerv1.DerivedAddress
}

func (f *fakeDeriver) DeriveAddresses(_ context.Context, req *connect.Request[signerv1.DeriveAddressesRequest]) (*connect.Response[signerv1.DeriveAddressesResponse], error) {
	if f.err != nil {
		return nil, f.err
	}
	f.batches = append(f.batches, len(req.Msg.GetDerivations()))
	var out []*signerv1.DerivedAddress
	for _, d := range req.Msg.GetDerivations() {
		if d.GetChain() != signerv1.Chain_CHAIN_TON || d.GetAddressType() != signerv1.AddressType_ADDRESS_TYPE_UNSPECIFIED {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("not a TON derivation"))
		}
		out = append(out, &signerv1.DerivedAddress{Derivation: d, Address: fmt.Sprintf("%s/%d", req.Msg.GetKeyId(), d.GetSequence()), PublicKey: []byte{1}})
	}
	if f.mangle != nil {
		out = f.mangle(out)
	}
	return connect.NewResponse(&signerv1.DeriveAddressesResponse{Addresses: out}), nil
}

func TestDeriveAddresses(t *testing.T) {
	derive := func(f *fakeDeriver, keyID string, sequences ...uint32) ([]signer.DerivedAddress, error) {
		s := &Signer{client: f, timeout: time.Second}
		return s.DeriveAddresses(context.Background(), signer.DeriveRequest{KeyID: keyID, Blockchain: wconstants.BlockchainTypeTON, Sequences: sequences})
	}

	t.Run("requests are split by the limit of dv-signer and keep the order", func(t *testing.T) {
		sequences := make([]uint32, maxDerivations+5)
		for i := range sequences {
			sequences[i] = uint32(i) //nolint:gosec
		}
		f := &fakeDeriver{}
		got, err := derive(f, "k", sequences...)
		require.NoError(t, err)
		require.Equal(t, []int{maxDerivations, 5}, f.batches)
		require.Len(t, got, len(sequences))
		for i, a := range got {
			require.Equal(t, fmt.Sprintf("k/%d", i), a.Address)
		}
	})

	t.Run("answers for other derivations are refused", func(t *testing.T) {
		swap := func(a []*signerv1.DerivedAddress) []*signerv1.DerivedAddress { a[0], a[1] = a[1], a[0]; return a }
		_, err := derive(&fakeDeriver{mangle: swap}, "k", 1, 2)
		require.Error(t, err)
		cut := func(a []*signerv1.DerivedAddress) []*signerv1.DerivedAddress { return a[:1] }
		_, err = derive(&fakeDeriver{mangle: cut}, "k", 1, 2)
		require.Error(t, err)
	})

	t.Run("a locked vault is retryable", func(t *testing.T) {
		_, err := derive(&fakeDeriver{err: connect.NewError(connect.CodeFailedPrecondition, errors.New("locked"))}, "k", 1)
		require.ErrorIs(t, err, signer.ErrUnavailable)
	})

	t.Run("no key id", func(t *testing.T) {
		_, err := derive(&fakeDeriver{}, "", 1)
		require.Error(t, err)
	})
}

func TestNewOwnerBindingsTON(t *testing.T) {
	hasTON := func(s *Signer) bool {
		bindings, err := s.newOwnerBindings()
		require.NoError(t, err)
		for _, b := range bindings {
			if b.GetChain() == signerv1.Chain_CHAIN_TON {
				return true
			}
		}
		return false
	}
	require.False(t, hasTON(&Signer{}), "dv-signer without ton must still create keys")
	require.True(t, hasTON(&Signer{ton: true}))
}
