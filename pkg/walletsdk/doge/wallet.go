package doge

import (
	"fmt"

	"github.com/dv-net/go-bip39"
	"github.com/ltcsuite/ltcd/btcec/v2"
	"github.com/ltcsuite/ltcd/chaincfg"
	"github.com/ltcsuite/ltcd/ltcutil"
	"github.com/ltcsuite/ltcd/ltcutil/hdkeychain"
)

type AddressType string

const (
	AddressTypeP2PKH AddressType = "P2PKH" // Legacy
	AddressTypeP2SH  AddressType = "P2SH"  // SegWit (nested)
)

const purpose = 44

func (t AddressType) Validate() error {
	switch t {
	case AddressTypeP2PKH, AddressTypeP2SH:
		return nil
	default:
		return fmt.Errorf("unsupported address type: %s", t)
	}
}

type WalletSDK struct {
	chainParams *chaincfg.Params
}

func NewWalletSDK(chainParams *chaincfg.Params) *WalletSDK {
	if chainParams == nil {
		chainParams = &DogecoinMainNetParams
	}

	return &WalletSDK{
		chainParams: chainParams,
	}
}

func (s *WalletSDK) ChainParams() *chaincfg.Params {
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

func (s *WalletSDK) GenerateAddress(mnemonic, passphrase string, sequenceNumber uint32) (*GenerateAddressData, error) {
	if !bip39.IsMnemonicValid(mnemonic) {
		return nil, fmt.Errorf("invalid mnemonic")
	}

	masterKey, changeKey, err := s.changeKey(bip39.NewSeed(mnemonic, passphrase))
	if err != nil {
		return nil, err
	}

	childKey, err := changeKey.Derive(sequenceNumber)
	if err != nil {
		return nil, fmt.Errorf("failed to derive address key: %w", err)
	}

	privKey, err := childKey.ECPrivKey()
	if err != nil {
		return nil, fmt.Errorf("failed to get EC private key: %w", err)
	}
	pubKey := privKey.PubKey()

	addr, err := s.addressFromPubKey(pubKey)
	if err != nil {
		return nil, fmt.Errorf("failed to create P2PKH address: %w", err)
	}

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

func (s *WalletSDK) AddressFromPrivateKey(privateKeyWIF string) (string, *btcec.PrivateKey, error) {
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

func (s *WalletSDK) DecodeAddressType(address string) (AddressType, error) {
	return DecodeAddressType(address, s.chainParams)
}

func (s *WalletSDK) ValidateAddress(address string) bool {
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
	default:
		return "", fmt.Errorf("unknown address type: %T", addr)
	}
}

// addressFromPubKey encodes the public key as a P2PKH address.
func (s *WalletSDK) addressFromPubKey(pubKey *btcec.PublicKey) (ltcutil.Address, error) {
	return ltcutil.NewAddressPubKeyHash(ltcutil.Hash160(pubKey.SerializeCompressed()), s.chainParams)
}

// AccountPath is the path of the change-level node; coin type 3 on testnet too.
const AccountPath = "m/44'/3'/0'/0"

// changeKey derives the master key and the change-level node m/44'/3'/0'/0 from the seed.
func (s *WalletSDK) changeKey(seed []byte) (*hdkeychain.ExtendedKey, *hdkeychain.ExtendedKey, error) {
	masterKey, err := hdkeychain.NewMaster(seed, s.chainParams)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create master key: %w", err)
	}

	key := masterKey
	for _, idx := range []uint32{hdkeychain.HardenedKeyStart + purpose, hdkeychain.HardenedKeyStart + 3, hdkeychain.HardenedKeyStart + 0, 0} {
		if key, err = key.Derive(idx); err != nil {
			return nil, nil, fmt.Errorf("failed to derive %d: %w", idx, err)
		}
	}

	return masterKey, key, nil
}

// AccountKey returns the compressed public key and the chain code of the change-level node.
func (s *WalletSDK) AccountKey(seed []byte) ([]byte, []byte, error) {
	_, changeKey, err := s.changeKey(seed)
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
func (s *WalletSDK) AddressFromAccount(pubKey, chainCode []byte, sequence uint32) (string, error) {
	node := hdkeychain.NewExtendedKey(s.chainParams.HDPublicKeyID[:], pubKey, chainCode, []byte{0, 0, 0, 0}, 4, 0, false)
	child, err := node.Derive(sequence)
	if err != nil {
		return "", fmt.Errorf("failed to derive address key: %w", err)
	}

	childPubKey, err := child.ECPubKey()
	if err != nil {
		return "", fmt.Errorf("failed to get address public key: %w", err)
	}

	addr, err := s.addressFromPubKey(childPubKey)
	if err != nil {
		return "", err
	}

	return addr.String(), nil
}
