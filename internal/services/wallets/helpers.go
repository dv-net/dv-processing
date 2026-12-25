package wallets

import (
	"fmt"

	"github.com/dv-net/dv-processing/internal/config"
	"github.com/dv-net/dv-processing/pkg/walletsdk/btc"
	"github.com/dv-net/dv-processing/pkg/walletsdk/doge"
	"github.com/dv-net/dv-processing/pkg/walletsdk/ltc"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

// checkWalletsEnabled refuses new wallets of a blockchain that has none while it is disabled
// (config.Blockchain.WalletBlockchains).
func checkWalletsEnabled(conf *config.Config, blockchain wconstants.BlockchainType) error {
	if blockchain == wconstants.BlockchainTypeTON && !conf.Blockchain.TON.Enabled {
		return fmt.Errorf("%s is not enabled", blockchain)
	}
	return nil
}

// AddressTypeByBlockchain returns the default address type by blockchain type.
func AddressTypeByBlockchain(blockchain wconstants.BlockchainType) (string, error) {
	if !blockchain.Valid() {
		return "", fmt.Errorf("invalid blockchain type: %s", blockchain)
	}

	switch blockchain {
	case wconstants.BlockchainTypeBitcoin:
		return string(btc.AddressTypeP2WPKH), nil
	case wconstants.BlockchainTypeLitecoin:
		return string(ltc.AddressTypeP2WPKH), nil
	case wconstants.BlockchainTypeDogecoin:
		return string(doge.AddressTypeP2PKH), nil
	default:
		return "", nil
	}
}
