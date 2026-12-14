package ltc

import (
	"fmt"

	"github.com/dv-net/go-bip39"
	"github.com/ltcsuite/ltcd/btcec/v2"
	"github.com/ltcsuite/ltcd/btcec/v2/schnorr"
	"github.com/ltcsuite/ltcd/chaincfg"
	"github.com/ltcsuite/ltcd/ltcutil"
	"github.com/ltcsuite/ltcd/ltcutil/hdkeychain"
	"github.com/ltcsuite/ltcd/txscript"
)

// AddressType represents the type of a Bitcoin address.
type AddressType string

const (
	AddressTypeP2PKH  AddressType = "P2PKH"  // Legacy
	AddressTypeP2SH   AddressType = "P2SH"   // SegWit (nested)
	AddressTypeP2WPKH AddressType = "P2WPKH" // Native SegWit (Bech32)
	AddressTypeP2TR   AddressType = "P2TR"   // Taproot
)

// Validate
func (t AddressType) Validate() error {
	switch t {
	case AddressTypeP2PKH, AddressTypeP2SH, AddressTypeP2WPKH, AddressTypeP2TR:
		return nil
	default:
		return fmt.Errorf("unsupported address type: %s", t)
	}
}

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

	Address       ltcutil.Address
	PublicKey     *btcec.PublicKey
	PrivateKey    *btcec.PrivateKey
	PrivateKeyWIF *ltcutil.WIF
	MasterKey     *hdkeychain.ExtendedKey
	Sequence      uint32
}

func (s GenerateAddressData) AddressPubKey() (string, error) {
	address, err := ltcutil.NewAddressPubKey(s.PublicKey.SerializeCompressed(), s.chainParams)
	if err != nil {
		return "", fmt.Errorf("failed to create public key: %w", err)
	}

	return address.String(), nil
}

func (s WalletSDK) GenerateAddress(addressType AddressType, mnemonic, passphrase string, sequenceNumber uint32) (*GenerateAddressData, error) {
	// Check mnemonic and passphrase
	if !bip39.IsMnemonicValid(mnemonic) {
		return nil, fmt.Errorf("invalid mnemonic")
	}

	// if passphrase == "" {
	// 	return nil, fmt.Errorf("passphrase is required")
	// }

	if err := addressType.Validate(); err != nil {
		return nil, err
	}

	masterKey, changeKey, err := s.changeKey(addressType, bip39.NewSeed(mnemonic, passphrase))
	if err != nil {
		return nil, err
	}

	childKey, err := changeKey.Derive(sequenceNumber)
	if err != nil {
		return nil, fmt.Errorf("failed to derive address key: %w", err)
	}

	// Get private key and public keys
	privKey, err := childKey.ECPrivKey()
	if err != nil {
		return nil, fmt.Errorf("failed to get EC private key: %w", err)
	}
	pubKey := privKey.PubKey()

	addr, err := s.addressFromPubKey(addressType, pubKey)
	if err != nil {
		return nil, err
	}

	// Generate WIF from private key.
	wif, err := ltcutil.NewWIF(privKey, s.chainParams, true)
	if err != nil {
		return nil, fmt.Errorf("failed to generate WIF: %w", err)
	}

	data := &GenerateAddressData{
		chainParams:   s.chainParams,
		Address:       addr,
		PublicKey:     pubKey,
		PrivateKey:    privKey,
		PrivateKeyWIF: wif,
		MasterKey:     masterKey,
		Sequence:      sequenceNumber,
	}

	return data, nil
}

func (s WalletSDK) AddressFromPrivateKey(privateKeyWIF string) (string, *btcec.PrivateKey, error) {
	wif, err := ltcutil.DecodeWIF(privateKeyWIF)
	if err != nil {
		return "", nil, fmt.Errorf("failed to decode WIF: %w", err)
	}
	privKey := wif.PrivKey
	pubKey := privKey.PubKey()

	pubKeyHash := ltcutil.Hash160(pubKey.SerializeCompressed())
	addr, err := ltcutil.NewAddressPubKeyHash(pubKeyHash, s.chainParams)
	if err != nil {
		return "", nil, fmt.Errorf("failed to generate address: %w", err)
	}

	return addr.EncodeAddress(), privKey, nil
}

func (s WalletSDK) DecodeAddressType(address string) (AddressType, error) {
	return DecodeAddressType(address, s.chainParams)
}

func (s WalletSDK) ValidateAddress(address string) bool {
	_, err := ltcutil.DecodeAddress(address, s.chainParams)
	return err == nil
}

func DecodeAddressType(address string, chainParams *chaincfg.Params) (AddressType, error) {
	addr, err := ltcutil.DecodeAddress(address, chainParams)
	if err != nil {
		return "", fmt.Errorf("failed to decode address: %w", err)
	}

	switch addr := addr.(type) {
	case *ltcutil.AddressPubKeyHash:
		return AddressTypeP2PKH, nil
	case *ltcutil.AddressScriptHash:
		return AddressTypeP2SH, nil
	case *ltcutil.AddressWitnessPubKeyHash:
		return AddressTypeP2WPKH, nil
	case *ltcutil.AddressTaproot:
		return AddressTypeP2TR, nil
	default:
		return "", fmt.Errorf("unknown address type: %T", addr)
	}
}

// addressFromPubKey encodes the public key as an address of the type.
func (s WalletSDK) addressFromPubKey(addressType AddressType, pubKey *btcec.PublicKey) (ltcutil.Address, error) {
	var (
		addr ltcutil.Address
		err  error
	)

	switch addressType {
	case AddressTypeP2PKH: // Legacy address P2PKH.
		pubKeyHash := ltcutil.Hash160(pubKey.SerializeCompressed())
		addr, err = ltcutil.NewAddressPubKeyHash(pubKeyHash, s.chainParams)
		if err != nil {
			return nil, fmt.Errorf("failed to create P2PKH address: %w", err)
		}
	case AddressTypeP2SH: // SegWit (nested segwit) address
		pubKeyHash := ltcutil.Hash160(pubKey.SerializeCompressed())
		witAddr, err := ltcutil.NewAddressWitnessPubKeyHash(pubKeyHash, s.chainParams)
		if err != nil {
			return nil, fmt.Errorf("failed to create witness address: %w", err)
		}
		redeemScript, err := txscript.PayToAddrScript(witAddr)
		if err != nil {
			return nil, fmt.Errorf("failed to create redeem script: %w", err)
		}
		addr, err = ltcutil.NewAddressScriptHash(redeemScript, s.chainParams)
		if err != nil {
			return nil, fmt.Errorf("failed to create P2SH address: %w", err)
		}
	case AddressTypeP2WPKH: // Native SegWit (Bech32) address
		pubKeyHash := ltcutil.Hash160(pubKey.SerializeCompressed())
		addr, err = ltcutil.NewAddressWitnessPubKeyHash(pubKeyHash, s.chainParams)
		if err != nil {
			return nil, fmt.Errorf("failed to create P2WPKH address: %w", err)
		}
	case AddressTypeP2TR: // Taproot address
		tapKey := txscript.ComputeTaprootKeyNoScript(pubKey)
		tweakedPubKeyHash := schnorr.SerializePubKey(tapKey)
		addr, err = ltcutil.NewAddressTaproot(tweakedPubKeyHash, s.chainParams)
		if err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unsupported address type")
	}

	return addr, nil
}

// purpose returns the BIP purpose of the address type.
func purpose(addressType AddressType) (uint32, error) {
	switch addressType {
	case AddressTypeP2PKH:
		return 44, nil
	case AddressTypeP2SH:
		return 49, nil
	case AddressTypeP2WPKH:
		return 84, nil
	case AddressTypeP2TR:
		return 86, nil
	default:
		return 0, fmt.Errorf("unsupported address type")
	}
}

// AccountPath returns the path of the change-level node of the address type.
func AccountPath(addressType AddressType) (string, error) {
	p, err := purpose(addressType)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("m/%d'/2'/0'/0", p), nil
}

// changeKey derives the master key and the change-level node m/purpose'/2'/0'/0 from the seed.
func (s WalletSDK) changeKey(addressType AddressType, seed []byte) (*hdkeychain.ExtendedKey, *hdkeychain.ExtendedKey, error) {
	p, err := purpose(addressType)
	if err != nil {
		return nil, nil, err
	}

	masterKey, err := hdkeychain.NewMaster(seed, s.chainParams)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create master key: %w", err)
	}

	// Derivation path: m / purpose' / 2' / 0' / 0 / sequenceNumber.
	key := masterKey
	for _, idx := range []uint32{hdkeychain.HardenedKeyStart + p, hdkeychain.HardenedKeyStart + 2, hdkeychain.HardenedKeyStart + 0, 0} {
		if key, err = key.Derive(idx); err != nil {
			return nil, nil, fmt.Errorf("failed to derive %d: %w", idx, err)
		}
	}

	return masterKey, key, nil
}

// AccountKey returns the compressed public key and the chain code of the change-level node.
// Addresses are derived from them by AddressFromAccount, without private keys.
func (s WalletSDK) AccountKey(addressType AddressType, seed []byte) ([]byte, []byte, error) {
	_, changeKey, err := s.changeKey(addressType, seed)
	if err != nil {
		return nil, nil, err
	}

	pubKey, err := changeKey.ECPubKey()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get change public key: %w", err)
	}

	return pubKey.SerializeCompressed(), changeKey.ChainCode(), nil
}

// AddressFromAccount derives the address of the sequence from the change-level public node.
func (s WalletSDK) AddressFromAccount(addressType AddressType, pubKey, chainCode []byte, sequence uint32) (string, error) {
	node := hdkeychain.NewExtendedKey(s.chainParams.HDPublicKeyID[:], pubKey, chainCode, []byte{0, 0, 0, 0}, 4, 0, false)
	child, err := node.Derive(sequence)
	if err != nil {
		return "", fmt.Errorf("failed to derive address key: %w", err)
	}

	childPubKey, err := child.ECPubKey()
	if err != nil {
		return "", fmt.Errorf("failed to get address public key: %w", err)
	}

	addr, err := s.addressFromPubKey(addressType, childPubKey)
	if err != nil {
		return "", err
	}

	return addr.String(), nil
}
