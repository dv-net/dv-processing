package fsmevm

import (
	"context"

	"github.com/dv-net/dv-processing/internal/fsm/signctx"
	"github.com/dv-net/dv-processing/internal/signer"
)

// gasTopUpSignContext is the sign context of the native coin sent from the processing wallet
// to the transfer's source wallet to pay the transfer fee.
func (s *FSM) gasTopUpSignContext(ctx context.Context) (signer.Context, error) {
	return signctx.ToOwned(ctx, s.bs.Wallets(), s.transfer, s.evm.Blockchain(), signer.PurposeGasTopUp, s.transfer.GetFromAddress())
}

// transferSignContext is the sign context of the transfer itself.
func (s *FSM) transferSignContext(ctx context.Context) (signer.Context, error) {
	return signctx.Transfer(ctx, s.bs.Wallets(), s.transfer, s.evm.Blockchain())
}
