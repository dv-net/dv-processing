package ton

import (
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/dv-net/go-bip39"
)

const (
	// coinType is the SLIP-0044 coin type for TON.
	coinType uint32 = 607

	// basechain is the workchain all deposit wallets live in.
	basechain int8 = 0
)

// walletV5R1Code is the code cell of the official wallet v5r1 contract
// (github.com/ton-blockchain/wallet-contract-v5). Only its representation hash
// and depth are needed to compute the StateInit hash, i.e. the address.
// Values taken from @ton/ton WalletContractV5R1: init.code.hash() / init.code.depth().
var walletV5R1Code = cellRef{
	hash:  mustHash32("20834b7b72b112147e1b2fb457b84e74d1a30f04f737d4f62a668e9552d2b72f"),
	depth: 6,
}

var (
	ErrAddressMismatch = errors.New("address does not match derived key")
	ErrInvalidMnemonic = errors.New("invalid bip39 mnemonic")
)

type WalletSDK struct {
	chainParams *ChainParams
}

// NewWalletSDK creates a new WalletSDK instance. Wallets are v5r1 in the basechain.
func NewWalletSDK(chainParams *ChainParams) *WalletSDK {
	return &WalletSDK{chainParams: chainParams}
}

// ChainParams returns the network parameters of the SDK.
func (s *WalletSDK) ChainParams() *ChainParams { return s.chainParams }

// DerivationPath returns the SLIP-0010 path m/44'/607'/sequence' (all hardened).
// This is the path Tonkeeper, OKX and Trust Wallet use when importing a BIP39 mnemonic,
// so a processing wallet can be opened in those wallets with the same mnemonic.
// Changing it changes every derived address.
func DerivationPath(sequence uint32) []uint32 {
	return []uint32{44, coinType, sequence}
}

// GenerateKey derives the ed25519 key pair and v5r1 wallet address from a BIP39 mnemonic (12–24 words).
// The returned address is non-bounceable, as recommended for wallets that may not be deployed yet.
func (s *WalletSDK) GenerateKey(mnemonic string, passphrase string, sequence uint32) (ed25519.PrivateKey, Address, error) {
	if !bip39.IsMnemonicValid(mnemonic) {
		return nil, Address{}, ErrInvalidMnemonic
	}

	seed := bip39.NewSeed(mnemonic, passphrase)

	privateKey, err := deriveEd25519(seed, DerivationPath(sequence))
	if err != nil {
		return nil, Address{}, fmt.Errorf("derive ed25519 key: %w", err)
	}

	pub, _ := privateKey.Public().(ed25519.PublicKey)

	return privateKey, s.WalletAddress(pub), nil
}

// WalletAddress computes the wallet v5r1 address for the public key.
func (s *WalletSDK) WalletAddress(pub ed25519.PublicKey) Address {
	return Address{
		Workchain: basechain,
		Hash:      walletV5R1StateInitHash(pub, basechain, s.chainParams.GlobalID, 0),
		TestOnly:  s.chainParams.TestOnly,
	}
}

func (s *WalletSDK) AddressWallet(mnemonic string, passphrase string, sequence uint32) (string, error) {
	_, addr, err := s.GenerateKey(mnemonic, passphrase, sequence)
	if err != nil {
		return "", err
	}
	return addr.String(), nil
}

// AddressSecret returns the hex-encoded 32-byte ed25519 private key seed.
func (s *WalletSDK) AddressSecret(address string, mnemonic string, passphrase string, sequence uint32) (string, error) {
	privateKey, err := s.keyForAddress(address, mnemonic, passphrase, sequence)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(privateKey.Seed()), nil
}

// AddressPublic returns the hex-encoded 32-byte ed25519 public key.
func (s *WalletSDK) AddressPublic(address string, mnemonic string, passphrase string, sequence uint32) (string, error) {
	privateKey, err := s.keyForAddress(address, mnemonic, passphrase, sequence)
	if err != nil {
		return "", err
	}
	pub, _ := privateKey.Public().(ed25519.PublicKey)
	return hex.EncodeToString(pub), nil
}

func (s *WalletSDK) keyForAddress(address string, mnemonic string, passphrase string, sequence uint32) (ed25519.PrivateKey, error) {
	given, err := ParseAddress(address)
	if err != nil {
		return nil, err
	}

	privateKey, derived, err := s.GenerateKey(mnemonic, passphrase, sequence)
	if err != nil {
		return nil, err
	}

	// compare parsed addresses: the same account has several string forms (raw, EQ/UQ, testnet)
	if !given.Equal(derived) {
		return nil, ErrAddressMismatch
	}

	return privateKey, nil
}

// walletV5R1StateInitHash builds the StateInit of a fresh v5r1 wallet and returns its hash, which is the account id.
func walletV5R1StateInitHash(pub ed25519.PublicKey, workchain int8, networkGlobalID int32, subwallet uint16) [32]byte {
	var data bitBuilder
	data.putUint(1, 1)                                                        // is_signature_allowed
	data.putUint(0, 32)                                                       // seqno
	data.putUint(uint64(walletID(workchain, networkGlobalID, subwallet)), 32) // wallet_id
	data.putBytes(pub)                                                        // public_key: 256 bits
	data.putUint(0, 1)                                                        // extensions: empty dict

	// StateInit: split_depth:(Maybe) = 0, special:(Maybe) = 0, code:(Maybe ^Cell) = 1, data:(Maybe ^Cell) = 1, library:(HashmapE) = 0
	var stateInit bitBuilder
	stateInit.putUint(0b00110, 5)

	return cellHash(stateInit, walletV5R1Code, cellHash(data)).hash
}

// walletID is network_global_id XOR client context, where the client context is
// 1 bit "is client" = 1, int8 workchain, uint8 wallet version (v5r1 = 0), uint15 subwallet number.
func walletID(workchain int8, networkGlobalID int32, subwallet uint16) uint32 {
	context := uint32(1)<<31 | uint32(uint8(workchain))<<23 | uint32(subwallet&0x7fff) //nolint:gosec // int8 stored as two's complement
	return uint32(networkGlobalID) ^ context                                           //nolint:gosec
}

func mustHash32(s string) [32]byte {
	var h [32]byte
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 32 {
		panic("invalid 32-byte hex: " + s)
	}
	copy(h[:], b)
	return h
}
