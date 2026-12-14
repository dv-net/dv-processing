package bch

import (
	"fmt"
	"strings"

	"github.com/dv-net/go-bip39"
	"github.com/gcash/bchd/bchec"
	"github.com/gcash/bchd/chaincfg"
	"github.com/gcash/bchutil"
	"github.com/gcash/bchutil/base58"
	"github.com/gcash/bchutil/hdkeychain"
)

type WalletSDK struct {
	chainParams *chaincfg.Params
}

// NewWalletSDK creates a new WalletSDK instance.
//
// If chainParams is nil, the mainnet parameters will be used.
func NewWalletSDK(chainParams *chaincfg.Params) *WalletSDK {
	if chainParams == nil {
		chainParams = &chaincfg.MainNetParams
	}

	return &WalletSDK{
		chainParams: chainParams,
	}
}

// ChainParams returns the chain parameters for the wallet
func (s WalletSDK) ChainParams() *chaincfg.Params {
	return s.chainParams
}

type GenerateAddressData struct {
	chainParams *chaincfg.Params

	Address       *bchutil.AddressPubKeyHash
	PublicKey     *bchec.PublicKey
	PrivateKey    *bchec.PrivateKey
	PrivateKeyWIF *bchutil.WIF
	MasterKey     *hdkeychain.ExtendedKey
	Sequence      uint32
}

func (s GenerateAddressData) AddressPubKey() (string, error) {
	address, err := bchutil.NewAddressPubKey(s.PublicKey.SerializeCompressed(), s.chainParams)
	if err != nil {
		return "", fmt.Errorf("failed to create public key: %w", err)
	}

	return address.String(), nil
}

func (s WalletSDK) GenerateAddress(mnemonic, passphrase string, sequenceNumber uint32) (*GenerateAddressData, error) {
	if !bip39.IsMnemonicValid(mnemonic) {
		return nil, fmt.Errorf("invalid mnemonic")
	}

	masterKey, changeKey, err := s.changeKey(bip39.NewSeed(mnemonic, passphrase))
	if err != nil {
		return nil, err
	}

	// Derive the address key using the sequence number
	addrKey, err := changeKey.Child(sequenceNumber)
	if err != nil {
		return nil, fmt.Errorf("failed to derive address key: %w", err)
	}

	// Generate the public key from the address key
	pubKey, err := addrKey.ECPubKey()
	if err != nil {
		return nil, fmt.Errorf("failed to get public key: %w", err)
	}

	privKey, err := addrKey.ECPrivKey()
	if err != nil {
		return nil, fmt.Errorf("failed to get private key: %w", err)
	}

	privateKeyWIF, err := bchutil.NewWIF(privKey, s.chainParams, true)
	if err != nil {
		return nil, fmt.Errorf("failed to create private WIF: %w", err)
	}

	// Create HASH160 of the public key
	pubKeyHash := bchutil.Hash160(pubKey.SerializeCompressed())

	address, err := bchutil.NewAddressPubKeyHash(pubKeyHash, s.chainParams)
	if err != nil {
		return nil, fmt.Errorf("failed to create public address: %w", err)
	}

	return &GenerateAddressData{
		chainParams: s.chainParams,

		Address:       address,
		PublicKey:     pubKey,
		PrivateKey:    privKey,
		PrivateKeyWIF: privateKeyWIF,
		MasterKey:     masterKey,
		Sequence:      sequenceNumber,
	}, nil
}

func (s WalletSDK) AddressFromPrivateKey(privateKeyWIF string) (string, *bchec.PrivateKey, error) {
	wif, err := bchutil.DecodeWIF(privateKeyWIF)
	if err != nil {
		return "", nil, fmt.Errorf("decode WIF: %w", err)
	}

	pubKeyHash := bchutil.Hash160(wif.PrivKey.PubKey().SerializeCompressed())

	address, err := bchutil.NewAddressPubKeyHash(pubKeyHash, s.chainParams)
	if err != nil {
		return "", nil, fmt.Errorf("failed to create public address: %w", err)
	}

	return address.String(), wif.PrivKey, nil
}

func DecodeAddressToCashAddr(address string, params *chaincfg.Params) (string, error) {
	addr, err := bchutil.DecodeAddress(address, params)
	if err != nil {
		return "", fmt.Errorf("failed to decode address: %w", err)
	}

	if strings.HasPrefix(address, "1") || strings.HasPrefix(address, "3") || strings.HasPrefix(address, "2") {
		switch a := addr.(type) {
		// LegacyAddressPubKeyHash - legacy-address P2PKH
		case *bchutil.LegacyAddressPubKeyHash:
			cashAddr, err := bchutil.NewAddressPubKeyHash(a.Hash160()[:], params)
			if err != nil {
				return "", err
			}

			return cashAddr.String(), nil
		// LegacyAddressScriptHash - legacy-address P2SH
		case *bchutil.LegacyAddressScriptHash:
			cashAddr, err := bchutil.NewAddressScriptHashFromHash(a.Hash160()[:], params)
			if err != nil {
				return "", err
			}

			return cashAddr.String(), nil
		default:
			return "", fmt.Errorf("unsupported address type %T", addr)
		}
	}

	return addr.String(), nil
}

func DecodeAddressToLegacyAddr(address string, params *chaincfg.Params) (string, error) {
	addr, err := bchutil.DecodeAddress(address, params)
	if err != nil {
		return "", fmt.Errorf("failed to decode address: %w", err)
	}

	switch a := addr.(type) {
	// If the address is already Legacy, we return its string performance.
	case *bchutil.LegacyAddressPubKeyHash:
		return a.String(), nil
	case *bchutil.LegacyAddressScriptHash:
		return a.String(), nil

	// If the address is set in cashddr format, it is necessary to create Legacy.
	case *bchutil.AddressPubKeyHash:
		// We transform into Legacy -format using Base58 - Checkencode.
		legacy := base58.CheckEncode(a.Hash160()[:], params.LegacyPubKeyHashAddrID)
		return legacy, nil
	case *bchutil.AddressScriptHash:
		legacy := base58.CheckEncode(a.Hash160()[:], params.LegacyScriptHashAddrID)
		return legacy, nil
	default:
		return "", fmt.Errorf("unsupported address type %T", addr)
	}
}

func IsCashAddrAddress(address string, params *chaincfg.Params) (bool, error) {
	addr, err := bchutil.DecodeAddress(address, params)
	if err != nil {
		return false, fmt.Errorf("failed to decode address: %w", err)
	}

	switch addr.(type) {
	// AddressPubKeyHash - cashAddr-address P2PKH
	case *bchutil.AddressPubKeyHash:
		return true, nil
	// AddressScriptHash - cashAddr-address P2SH
	case *bchutil.AddressScriptHash:
		return true, nil
	default:
		return false, nil
	}
}

func IsLegacyAddress(address string, params *chaincfg.Params) (bool, error) {
	addr, err := bchutil.DecodeAddress(address, params)
	if err != nil {
		return false, fmt.Errorf("failed to decode address: %w", err)
	}

	switch addr.(type) {
	// LegacyAddressPubKeyHash - legacy-address P2PKH
	case *bchutil.LegacyAddressPubKeyHash:
		return true, nil
	// LegacyAddressScriptHash - legacy-address P2SH
	case *bchutil.LegacyAddressScriptHash:
		return true, nil
	default:
		return false, nil
	}
}

// Bitcoin Cash
func (s WalletSDK) ValidateAddress(address string) bool {
	_, err := bchutil.DecodeAddress(address, s.chainParams)
	return err == nil
}

// AccountPath returns the path of the change-level node; the coin type comes from the chain parameters.
func (s WalletSDK) AccountPath() string {
	return fmt.Sprintf("m/44'/%d'/0'/0", s.chainParams.HDCoinType)
}

// changeKey derives the master key and the change-level node m/44'/coin'/0'/0 from the seed.
// It uses bchutil Child, as GenerateAddress always did: addresses issued before must not change.
func (s WalletSDK) changeKey(seed []byte) (*hdkeychain.ExtendedKey, *hdkeychain.ExtendedKey, error) {
	masterKey, err := hdkeychain.NewMaster(seed, s.chainParams)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create master key: %w", err)
	}

	key := masterKey
	for _, idx := range []uint32{hdkeychain.HardenedKeyStart + 44, hdkeychain.HardenedKeyStart + s.chainParams.HDCoinType, hdkeychain.HardenedKeyStart + 0, 0} {
		if key, err = key.Child(idx); err != nil {
			return nil, nil, fmt.Errorf("failed to derive %d: %w", idx, err)
		}
	}

	return masterKey, key, nil
}

// AccountKey returns the compressed public key and the chain code of the change-level node.
func (s WalletSDK) AccountKey(seed []byte) ([]byte, []byte, error) {
	_, changeKey, err := s.changeKey(seed)
	if err != nil {
		return nil, nil, err
	}

	pubKey, err := changeKey.ECPubKey()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get change public key: %w", err)
	}

	// bchutil has no chain code accessor: take it from the serialized public key,
	// version(4) depth(1) fingerprint(4) child(4) chain code(32) key(33) checksum(4)
	neutered, err := changeKey.Neuter()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to neuter change key: %w", err)
	}
	serialized := base58.Decode(neutered.String())
	if len(serialized) != 82 {
		return nil, nil, fmt.Errorf("unexpected extended key length %d", len(serialized))
	}
	chainCode := append([]byte(nil), serialized[13:45]...)

	return pubKey.SerializeCompressed(), chainCode, nil
}

// AddressFromAccount derives the address of the sequence from the change-level public node.
func (s WalletSDK) AddressFromAccount(pubKey, chainCode []byte, sequence uint32) (string, error) {
	node := hdkeychain.NewExtendedKey(s.chainParams.HDPublicKeyID[:], pubKey, chainCode, []byte{0, 0, 0, 0}, 4, 0, false)
	child, err := node.Child(sequence)
	if err != nil {
		return "", fmt.Errorf("failed to derive address key: %w", err)
	}

	childPubKey, err := child.ECPubKey()
	if err != nil {
		return "", fmt.Errorf("failed to get address public key: %w", err)
	}

	addr, err := bchutil.NewAddressPubKeyHash(bchutil.Hash160(childPubKey.SerializeCompressed()), s.chainParams)
	if err != nil {
		return "", fmt.Errorf("failed to create public address: %w", err)
	}

	return addr.String(), nil
}
