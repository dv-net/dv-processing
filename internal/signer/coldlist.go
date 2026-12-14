package signer

import (
	"strings"
	"time"

	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

// ColdList is a cold wallet list of an owner attested by dv-signer after a TOTP check.
// Processing keeps it and presents it with hot -> cold and hot -> processing signatures;
// dv-signer keeps only its current version.
type ColdList struct {
	// Chain is ColdListChain of the blockchains the list covers.
	Chain   string
	Version uint64
	// ActiveFrom is when dv-signer starts accepting the list (now + its cold_list_delay
	// at attestation).
	ActiveFrom time.Time
	// Addresses are normalized by dv-signer and sorted.
	Addresses []string
	// Raw is the list as dv-signer returned it (signer.v1.ColdWalletList).
	Raw []byte
}

// ColdListChain is the dv-signer chain whose cold list covers the blockchain: one list
// for all EVM networks, one per other blockchain.
func ColdListChain(blockchain wconstants.BlockchainType) string {
	if blockchain.IsEVM() {
		return "evm"
	}
	return blockchain.String()
}

// Active tells whether dv-signer accepts the list at t.
func (l *ColdList) Active(t time.Time) bool {
	return !t.Before(l.ActiveFrom)
}

// Contains tells whether the address of the blockchain is on the list, in the forms
// dv-signer normalizes: EVM lowercase hex, bech32 lowercase, cashaddr lowercase without
// the prefix, base58 as is.
func (l *ColdList) Contains(blockchain wconstants.BlockchainType, address string) bool {
	address = strings.TrimSpace(address)
	lower := strings.ToLower(address)
	switch {
	case blockchain.IsEVM():
		address = lower
	case blockchain == wconstants.BlockchainTypeBitcoinCash:
		if _, rest, ok := strings.Cut(lower, ":"); ok {
			lower = rest
		}
		address = lower
	case isBech32(lower):
		address = lower
	}
	for _, a := range l.Addresses {
		if a == address {
			return true
		}
	}
	return false
}

// isBech32 tells a segwit address of BTC or LTC (mainnet, testnet, regtest) by its prefix.
func isBech32(lower string) bool {
	for _, hrp := range []string{"bc1", "tb1", "bcrt1", "ltc1", "tltc1", "rltc1"} {
		if strings.HasPrefix(lower, hrp) {
			return true
		}
	}
	return false
}
