// Package bip32 derives change-level public nodes and their children for EVM and Tron,
// whose walletsdk derivation is plain BIP32 (gotron-sdk hd.DerivePrivateKeyForPath).
package bip32

import (
	"fmt"

	"github.com/btcsuite/btcd/btcutil/hdkeychain"
	"github.com/btcsuite/btcd/chaincfg"
)

// ChangeNode derives m/44'/coin'/0'/0 from the seed and returns its compressed public key
// and chain code.
func ChangeNode(seed []byte, coin uint32) ([]byte, []byte, error) {
	// chain params set only the version bytes, which are never serialized here
	key, err := hdkeychain.NewMaster(seed, &chaincfg.MainNetParams)
	if err != nil {
		return nil, nil, fmt.Errorf("create master key: %w", err)
	}

	for _, idx := range []uint32{hdkeychain.HardenedKeyStart + 44, hdkeychain.HardenedKeyStart + coin, hdkeychain.HardenedKeyStart + 0, 0} {
		if key, err = key.Derive(idx); err != nil {
			return nil, nil, fmt.Errorf("derive %d: %w", idx, err)
		}
	}

	pub, err := key.ECPubKey()
	if err != nil {
		return nil, nil, fmt.Errorf("change public key: %w", err)
	}

	return pub.SerializeCompressed(), key.ChainCode(), nil
}

// ChildPubKey derives the compressed public key of the sequence from a change-level public node.
func ChildPubKey(pubKey, chainCode []byte, sequence uint32) ([]byte, error) {
	node := hdkeychain.NewExtendedKey(chaincfg.MainNetParams.HDPublicKeyID[:], pubKey, chainCode, []byte{0, 0, 0, 0}, 4, 0, false)
	child, err := node.Derive(sequence)
	if err != nil {
		return nil, fmt.Errorf("derive address key: %w", err)
	}

	pub, err := child.ECPubKey()
	if err != nil {
		return nil, fmt.Errorf("address public key: %w", err)
	}

	return pub.SerializeCompressed(), nil
}
