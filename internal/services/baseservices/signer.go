package baseservices

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"time"

	"github.com/dv-net/mx/logger"

	"github.com/dv-net/dv-processing/internal/blockchains"
	"github.com/dv-net/dv-processing/internal/config"
	"github.com/dv-net/dv-processing/internal/services/wallets"
	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/signer/remote"
	"github.com/dv-net/dv-processing/internal/store"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

// newSigner connects to dv-signer, which keeps the keys of all owners and signs every
// transaction, and returns its identity key.
func newSigner(
	ctx context.Context,
	l logger.ExtendedLogger,
	conf *config.Config,
	st store.IStore,
	bc *blockchains.Blockchains,
	signerKeys *wallets.SignerKeys,
) (signer.Signer, ed25519.PublicKey, error) {
	if err := conf.Signer.Validate(); err != nil {
		return nil, nil, err
	}
	identity, err := conf.Signer.Identity()
	if err != nil {
		return nil, nil, err
	}

	rem, err := remote.New(conf.Signer, signerKeys, remote.Networks{EVMChainIDs: evmChainIDs(ctx, l, bc), TON: conf.Blockchain.TON.Enabled})
	if err != nil {
		return nil, nil, fmt.Errorf("dv-signer client: %w", err)
	}

	// a signer that is down or locked is not a reason not to start: it is retried per call
	checkCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := rem.Check(checkCtx); err != nil {
		if !errors.Is(err, signer.ErrUnavailable) {
			return nil, nil, fmt.Errorf("dv-signer: %w", err)
		}
		l.Warnw("dv-signer is not available at start", "error", err)
	}

	// owners created before dv-signer are migrated by the wallets service in the background
	if n, err := st.Wallets().Common().CountOwnersWithoutSignerKey(ctx); err != nil {
		l.Warnw("count owners without a dv-signer key", "error", err)
	} else if n > 0 {
		l.Warnw("owners without a dv-signer key: they are migrated to dv-signer in the background, "+
			"their transfers wait until then", "owners", n)
	}

	return rem, identity, nil
}

// evmChainIDs asks the nodes of the enabled EVM blockchains for their chain ids.
func evmChainIDs(ctx context.Context, l logger.ExtendedLogger, bc *blockchains.Blockchains) map[wconstants.BlockchainType]uint64 {
	ids := make(map[wconstants.BlockchainType]uint64)
	if bc == nil {
		return ids
	}

	for _, blockchain := range wconstants.EVMBlockchains() {
		evm, err := bc.GetEVMByBlockchain(blockchain)
		if err != nil || evm == nil || evm.Node() == nil {
			continue
		}

		callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		chainID, err := evm.Node().ChainID(callCtx)
		cancel()
		if err != nil || !chainID.IsUint64() {
			l.Warnw("chain id of the EVM blockchain is unknown: its processing wallets are not bound in dv-signer",
				"blockchain", blockchain, "error", err)
			continue
		}

		ids[blockchain] = chainID.Uint64()
	}

	return ids
}
