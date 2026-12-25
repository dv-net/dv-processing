package reference

import (
	"context"
	"errors"

	"github.com/dv-net/dv-processing/internal/signer"
)

// SignTON implements signer.Signer. Messages of dv-signer are compared with the ones of
// the official SDK instead, see pkg/walletsdk/ton/testdata.
func (s *Signer) SignTON(context.Context, signer.TONRequest) ([]byte, error) {
	return nil, errors.New("sign ton: not supported by the reference signer")
}
