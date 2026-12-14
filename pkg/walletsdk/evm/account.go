package evm

import (
	"fmt"
	"strings"

	"github.com/dv-net/dv-processing/pkg/walletsdk/internal/bip32"
	"github.com/ethereum/go-ethereum/crypto"
)

// AccountPath is the path of the change-level node, shared by all EVM networks.
const AccountPath = "m/44'/60'/0'/0"

// AccountKey returns the compressed public key and the chain code of the change-level node
// m/44'/60'/0'/0. Addresses are derived from them by AddressFromAccount, without private keys.
func AccountKey(seed []byte) ([]byte, []byte, error) {
	return bip32.ChangeNode(seed, 60)
}

// AddressFromAccount derives the address of the sequence from the change-level public node,
// lowercased like AddressWallet.
func AddressFromAccount(pubKey, chainCode []byte, sequence uint32) (string, error) {
	compressed, err := bip32.ChildPubKey(pubKey, chainCode, sequence)
	if err != nil {
		return "", err
	}

	pub, err := crypto.DecompressPubkey(compressed)
	if err != nil {
		return "", fmt.Errorf("decompress public key: %w", err)
	}

	return strings.ToLower(crypto.PubkeyToAddress(*pub).String()), nil
}
