package walletsdk

import (
	"errors"
	"fmt"

	"github.com/dv-net/dv-processing/pkg/walletsdk/btc"
	"github.com/dv-net/dv-processing/pkg/walletsdk/doge"
	"github.com/dv-net/dv-processing/pkg/walletsdk/evm"
	"github.com/dv-net/dv-processing/pkg/walletsdk/ltc"
	"github.com/dv-net/dv-processing/pkg/walletsdk/tron"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	"github.com/dv-net/go-bip39"
)

// AccountChain is a family of blockchains sharing keys and addresses: all EVM networks are one.
// The values are those of dv-signer (derive.Chain.String).
type AccountChain string

const (
	AccountChainBitcoin     AccountChain = "bitcoin"
	AccountChainLitecoin    AccountChain = "litecoin"
	AccountChainBitcoinCash AccountChain = "bitcoincash"
	AccountChainDogecoin    AccountChain = "dogecoin"
	AccountChainEVM         AccountChain = "evm"
	AccountChainTron        AccountChain = "tron"
)

// AccountKey is the public change-level node m/purpose'/coin'/0'/0 of an owner's branch.
// The address of a sequence is derived from it without private keys (AddressFromAccount).
type AccountKey struct {
	Chain AccountChain
	// AddressType is the BTC/LTC address type; empty for the other chains.
	AddressType string
	Path        string
	// PublicKey is the compressed secp256k1 key, 33 bytes.
	PublicKey []byte
	// ChainCode is the BIP32 chain code, 32 bytes.
	ChainCode []byte
}

var ErrNoAccountKey = errors.New("blockchain has no account key")

// AccountChainOf returns the account chain of the blockchain.
func AccountChainOf(blockchain wconstants.BlockchainType) (AccountChain, error) {
	switch blockchain {
	case wconstants.BlockchainTypeBitcoin:
		return AccountChainBitcoin, nil
	case wconstants.BlockchainTypeLitecoin:
		return AccountChainLitecoin, nil
	case wconstants.BlockchainTypeBitcoinCash:
		return AccountChainBitcoinCash, nil
	case wconstants.BlockchainTypeDogecoin:
		return AccountChainDogecoin, nil
	case wconstants.BlockchainTypeTron:
		return AccountChainTron, nil
	}

	if blockchain.IsEVM() {
		return AccountChainEVM, nil
	}

	return "", fmt.Errorf("%w: %s", ErrNoAccountKey, blockchain)
}

// HasAccountKey tells whether addresses of the blockchain derive from a public account key.
// TON has none: its ed25519 derivation is hardened, every address needs the seed.
func HasAccountKey(blockchain wconstants.BlockchainType) bool {
	_, err := AccountChainOf(blockchain)
	return err == nil
}

// AccountAddressType returns the address type that selects the account key: the BTC/LTC
// address type (validated), empty for the chains with one address type.
func AccountAddressType(chain AccountChain, addressType string) (string, error) {
	switch chain {
	case AccountChainBitcoin:
		if err := btc.AddressType(addressType).Validate(); err != nil {
			return "", err
		}
		return addressType, nil
	case AccountChainLitecoin:
		if err := ltc.AddressType(addressType).Validate(); err != nil {
			return "", err
		}
		return addressType, nil
	default:
		return "", nil
	}
}

// accountKeyIDs lists every (chain, address type) an owner has an account key for.
var accountKeyIDs = []struct {
	chain       AccountChain
	addressType string
}{
	{AccountChainBitcoin, string(btc.AddressTypeP2PKH)},
	{AccountChainBitcoin, string(btc.AddressTypeP2SH)},
	{AccountChainBitcoin, string(btc.AddressTypeP2WPKH)},
	{AccountChainBitcoin, string(btc.AddressTypeP2TR)},
	{AccountChainLitecoin, string(ltc.AddressTypeP2PKH)},
	{AccountChainLitecoin, string(ltc.AddressTypeP2SH)},
	{AccountChainLitecoin, string(ltc.AddressTypeP2WPKH)},
	{AccountChainLitecoin, string(ltc.AddressTypeP2TR)},
	{AccountChainBitcoinCash, ""},
	{AccountChainDogecoin, ""},
	{AccountChainEVM, ""},
	{AccountChainTron, ""},
}

// AccountPath returns the path of the account key of (chain, address type).
func (s *SDK) AccountPath(chain AccountChain, addressType string) (string, error) {
	switch chain {
	case AccountChainBitcoin:
		return btc.AccountPath(btc.AddressType(addressType))
	case AccountChainLitecoin:
		return ltc.AccountPath(ltc.AddressType(addressType))
	case AccountChainBitcoinCash:
		return s.BCH.AccountPath(), nil
	case AccountChainDogecoin:
		return doge.AccountPath, nil
	case AccountChainEVM:
		return evm.AccountPath, nil
	case AccountChainTron:
		return tron.AccountPath, nil
	default:
		return "", fmt.Errorf("%w: %s", ErrNoAccountKey, chain)
	}
}

// AccountKeys derives every account key of the mnemonic. It needs the seed: only the signer
// calls it.
func (s *SDK) AccountKeys(mnemonic, passphrase string) ([]AccountKey, error) {
	if !bip39.IsMnemonicValid(mnemonic) {
		return nil, errors.New("invalid mnemonic")
	}

	seed := bip39.NewSeed(mnemonic, passphrase)
	defer clear(seed)

	keys := make([]AccountKey, 0, len(accountKeyIDs))
	for _, id := range accountKeyIDs {
		key, err := s.accountKey(seed, id.chain, id.addressType)
		if err != nil {
			return nil, fmt.Errorf("account key %s %s: %w", id.chain, id.addressType, err)
		}
		keys = append(keys, key)
	}

	return keys, nil
}

func (s *SDK) accountKey(seed []byte, chain AccountChain, addressType string) (AccountKey, error) {
	path, err := s.AccountPath(chain, addressType)
	if err != nil {
		return AccountKey{}, err
	}

	var pub, chainCode []byte
	switch chain {
	case AccountChainBitcoin:
		pub, chainCode, err = s.BTC.AccountKey(btc.AddressType(addressType), seed)
	case AccountChainLitecoin:
		pub, chainCode, err = s.LTC.AccountKey(ltc.AddressType(addressType), seed)
	case AccountChainBitcoinCash:
		pub, chainCode, err = s.BCH.AccountKey(seed)
	case AccountChainDogecoin:
		pub, chainCode, err = s.Doge.AccountKey(seed)
	case AccountChainEVM:
		pub, chainCode, err = evm.AccountKey(seed)
	case AccountChainTron:
		pub, chainCode, err = tron.AccountKey(seed)
	}
	if err != nil {
		return AccountKey{}, err
	}

	return AccountKey{Chain: chain, AddressType: addressType, Path: path, PublicKey: pub, ChainCode: chainCode}, nil
}

// AddressFromAccount derives the address of the sequence in the blockchain from the account key,
// without private keys. It is the address AddressWallet returns for the same owner.
func (s *SDK) AddressFromAccount(blockchain wconstants.BlockchainType, key AccountKey, sequence uint32) (string, error) {
	chain, err := AccountChainOf(blockchain)
	if err != nil {
		return "", err
	}
	if key.Chain != chain {
		return "", fmt.Errorf("account key of %s for %s", key.Chain, blockchain)
	}

	path, err := s.AccountPath(key.Chain, key.AddressType)
	if err != nil {
		return "", err
	}
	if key.Path != path {
		return "", fmt.Errorf("account key path %q does not match %q", key.Path, path)
	}
	if len(key.PublicKey) != 33 || len(key.ChainCode) != 32 {
		return "", errors.New("malformed account key")
	}

	switch key.Chain {
	case AccountChainBitcoin:
		return s.BTC.AddressFromAccount(btc.AddressType(key.AddressType), key.PublicKey, key.ChainCode, sequence)
	case AccountChainLitecoin:
		return s.LTC.AddressFromAccount(ltc.AddressType(key.AddressType), key.PublicKey, key.ChainCode, sequence)
	case AccountChainBitcoinCash:
		return s.BCH.AddressFromAccount(key.PublicKey, key.ChainCode, sequence)
	case AccountChainDogecoin:
		return s.Doge.AddressFromAccount(key.PublicKey, key.ChainCode, sequence)
	case AccountChainEVM:
		return evm.AddressFromAccount(key.PublicKey, key.ChainCode, sequence)
	case AccountChainTron:
		return tron.AddressFromAccount(key.PublicKey, key.ChainCode, sequence)
	default:
		return "", fmt.Errorf("%w: %s", ErrNoAccountKey, key.Chain)
	}
}
