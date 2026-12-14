package bch_test

import (
	"fmt"

	"github.com/dv-net/dv-processing/pkg/walletsdk/bch"
	"github.com/gcash/bchd/chaincfg"
)

var (
	mnemonic   = "rubber cotton curious about boss into layer trial hidden under reason deliver visit shield decide pole venue border maze cake tip pulp shift off"
	passphrase = "47bf5455-607f-4f0e-a32e-ffe8a9fdb2d2" //nolint:gosec
)

func generateTestSegwitAddresses(count int) ([]*bch.GenerateAddressData, error) {
	wsdk := bch.NewWalletSDK(&chaincfg.MainNetParams)

	addresses := make([]*bch.GenerateAddressData, 0, count)
	for i := range count {
		addrData, err := wsdk.GenerateAddress(mnemonic, passphrase, uint32(i))
		if err != nil {
			return nil, fmt.Errorf("generate test segwit addresses: %w", err)
		}
		addresses = append(addresses, addrData)
	}

	return addresses, nil
}
