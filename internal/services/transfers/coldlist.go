package transfers

import (
	"context"
	"fmt"
	"time"

	"github.com/dv-net/dv-processing/internal/constants"
	"github.com/dv-net/dv-processing/rpccode"
)

// checkColdList refuses a transfer that dv-signer would not sign: hot -> cold and
// hot -> processing are signed only to addresses on the
// cold wallet list attested with TOTP (the processing wallet pays out anywhere without
// TOTP, so funds reach it only with the owner's consent).
func (s *Service) checkColdList(ctx context.Context, req *CreateTransferRequest) error {
	if req.walletFromType != constants.WalletTypeHot ||
		(req.walletToType != constants.WalletTypeCold && req.walletToType != constants.WalletTypeProcessing) {
		return nil
	}

	list, err := s.walletsSvc.Cold().List(ctx, req.OwnerID, req.Blockchain)
	if err != nil {
		return err
	}
	to := req.ToAddresses[0]
	if list == nil || !list.Contains(req.Blockchain, to) {
		return fmt.Errorf("%s wallet %s: %w", req.walletToType, to, rpccode.GetErrorByCode(rpccode.RPCCodeColdWalletNotAttested))
	}
	if !list.Active(time.Now()) {
		return fmt.Errorf("active from %s: %w", list.ActiveFrom.UTC().Format(time.RFC3339), rpccode.GetErrorByCode(rpccode.RPCCodeColdListNotActive))
	}
	return nil
}
