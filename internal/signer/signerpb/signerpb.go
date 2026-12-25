// Package signerpb converts between the signer types of processing and the dv-signer API
// (schema/signer/v1 in dv-signer), and verifies what dv-signer signs with its identity key.
package signerpb

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"time"

	signerv1 "github.com/dv-net/dv-signer/api/signer/v1"
	"github.com/dv-net/dv-signer/pkg/attest"
	"google.golang.org/protobuf/proto"

	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/pkg/walletsdk"
	"github.com/dv-net/dv-processing/pkg/walletsdk/btc"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

var chains = map[walletsdk.AccountChain]signerv1.Chain{
	walletsdk.AccountChainBitcoin:     signerv1.Chain_CHAIN_BITCOIN,
	walletsdk.AccountChainLitecoin:    signerv1.Chain_CHAIN_LITECOIN,
	walletsdk.AccountChainBitcoinCash: signerv1.Chain_CHAIN_BITCOIN_CASH,
	walletsdk.AccountChainDogecoin:    signerv1.Chain_CHAIN_DOGECOIN,
	walletsdk.AccountChainEVM:         signerv1.Chain_CHAIN_EVM,
	walletsdk.AccountChainTron:        signerv1.Chain_CHAIN_TRON,
}

// walletsdk address types of BTC and LTC (the same strings in both packages).
var addressTypes = map[string]signerv1.AddressType{
	string(btc.AddressTypeP2PKH):  signerv1.AddressType_ADDRESS_TYPE_P2PKH,
	string(btc.AddressTypeP2SH):   signerv1.AddressType_ADDRESS_TYPE_P2SH_P2WPKH,
	string(btc.AddressTypeP2WPKH): signerv1.AddressType_ADDRESS_TYPE_P2WPKH,
	string(btc.AddressTypeP2TR):   signerv1.AddressType_ADDRESS_TYPE_P2TR,
}

// Chain returns the dv-signer chain of an account chain.
func Chain(chain walletsdk.AccountChain) (signerv1.Chain, error) {
	c, ok := chains[chain]
	if !ok {
		return signerv1.Chain_CHAIN_UNSPECIFIED, fmt.Errorf("no dv-signer chain for %q", chain)
	}
	return c, nil
}

// BlockchainChain returns the dv-signer chain of a blockchain.
func BlockchainChain(blockchain wconstants.BlockchainType) (signerv1.Chain, error) {
	// TON has no account keys, hence no account chain
	if blockchain == wconstants.BlockchainTypeTON {
		return signerv1.Chain_CHAIN_TON, nil
	}
	chain, err := walletsdk.AccountChainOf(blockchain)
	if err != nil {
		return signerv1.Chain_CHAIN_UNSPECIFIED, err
	}
	return Chain(chain)
}

// AccountChain returns the account chain of a dv-signer chain.
func AccountChain(c signerv1.Chain) (walletsdk.AccountChain, bool) {
	for chain, v := range chains {
		if v == c {
			return chain, true
		}
	}
	return "", false
}

// AddressType returns the dv-signer address type: set for BTC and LTC, unspecified for
// the chains with one address type.
func AddressType(chain walletsdk.AccountChain, addressType string) (signerv1.AddressType, error) {
	if chain != walletsdk.AccountChainBitcoin && chain != walletsdk.AccountChainLitecoin {
		return signerv1.AddressType_ADDRESS_TYPE_UNSPECIFIED, nil
	}
	t, ok := addressTypes[addressType]
	if !ok {
		return signerv1.AddressType_ADDRESS_TYPE_UNSPECIFIED, fmt.Errorf("no dv-signer address type for %q", addressType)
	}
	return t, nil
}

// AddressTypeString returns the walletsdk address type of a dv-signer address type,
// empty for unspecified.
func AddressTypeString(t signerv1.AddressType) (string, bool) {
	if t == signerv1.AddressType_ADDRESS_TYPE_UNSPECIFIED {
		return "", true
	}
	for s, v := range addressTypes {
		if v == t {
			return s, true
		}
	}
	return "", false
}

// Derivation converts a derivation; nil stays nil.
func Derivation(d *signer.Derivation) (*signerv1.Derivation, error) {
	if d == nil {
		return nil, nil //nolint:nilnil // no derivation
	}

	if d.Blockchain == wconstants.BlockchainTypeTON {
		return &signerv1.Derivation{Chain: signerv1.Chain_CHAIN_TON, Sequence: d.Sequence}, nil
	}

	chain, err := walletsdk.AccountChainOf(d.Blockchain)
	if err != nil {
		return nil, err
	}
	c, err := Chain(chain)
	if err != nil {
		return nil, err
	}
	addressType, err := walletsdk.AccountAddressType(chain, d.AddressType)
	if err != nil {
		return nil, fmt.Errorf("derivation of %s: %w", d.Blockchain, err)
	}
	t, err := AddressType(chain, addressType)
	if err != nil {
		return nil, err
	}

	return &signerv1.Derivation{Chain: c, AddressType: t, Sequence: d.Sequence}, nil
}

// OwnedDestination converts an owned destination; nil stays nil.
func OwnedDestination(d *signer.Derivation) (*signerv1.OwnedDestination, error) {
	derivation, err := Derivation(d)
	if err != nil || derivation == nil {
		return nil, err
	}
	return &signerv1.OwnedDestination{Derivation: derivation}, nil
}

// SignContext converts the sign context for the dv-signer key.
func SignContext(keyID string, c signer.Context) (*signerv1.SignContext, error) {
	sc := &signerv1.SignContext{
		KeyId:     keyID,
		RequestId: c.RequestID,
		// processing purposes are numbered as SignPurpose
		Purpose: signerv1.SignPurpose(c.Purpose), //nolint:gosec // small enum
	}
	if c.ColdList != nil {
		cl := new(signerv1.ColdWalletList)
		if err := proto.Unmarshal(c.ColdList.Raw, cl); err != nil {
			return nil, fmt.Errorf("decode cold list: %w", err)
		}
		sc.ColdList = cl
	}
	return sc, nil
}

// ColdListChain returns signer.ColdListChain of the blockchains a list of the dv-signer
// chain covers.
func ColdListChain(c signerv1.Chain) (string, error) {
	for _, b := range wconstants.AllBlockchains {
		if bc, err := BlockchainChain(b); err == nil && bc == c {
			return signer.ColdListChain(b), nil
		}
	}
	return "", fmt.Errorf("no blockchain of dv-signer chain %s", c)
}

// ColdList checks the identity signature of a list returned by dv-signer and converts it.
func ColdList(identity ed25519.PublicKey, chain string, cl *signerv1.ColdWalletList) (*signer.ColdList, error) {
	msg, err := attest.ColdWalletList{
		KeyID: cl.GetKeyId(), Chain: uint32(cl.GetChain()), Version: cl.GetVersion(), //nolint:gosec // enum
		ActiveFrom: cl.GetActiveFrom(), Addresses: cl.GetAddresses(),
	}.Message()
	if err != nil {
		return nil, fmt.Errorf("cold list: %w", err)
	}
	if err := attest.Verify(identity, msg, cl.GetSignature()); err != nil {
		return nil, errors.New("cold list is not signed by the configured dv-signer identity")
	}

	raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(cl)
	if err != nil {
		return nil, fmt.Errorf("encode cold list: %w", err)
	}
	return &signer.ColdList{
		Chain:      chain,
		Version:    cl.GetVersion(),
		ActiveFrom: time.Unix(cl.GetActiveFrom(), 0),
		Addresses:  append([]string{}, cl.GetAddresses()...),
		Raw:        raw,
	}, nil
}

var ErrBadAccountKey = errors.New("account key is not signed by the configured dv-signer identity")

// VerifyAccountKey checks the identity signature of an account key (the format of
// AccountPublicKey.signature in common.proto).
func VerifyAccountKey(identity ed25519.PublicKey, key signer.AccountKey) error {
	c, err := Chain(key.Chain)
	if err != nil {
		return err
	}
	t, err := AddressType(key.Chain, key.AddressType)
	if err != nil {
		return err
	}
	if len(key.PublicKey) != 33 || len(key.ChainCode) != 32 || key.KeyID == "" {
		return fmt.Errorf("%w: malformed key", ErrBadAccountKey)
	}

	content := attest.AccountPublicKey{KeyID: key.KeyID, Chain: uint32(c), AddressType: uint32(t), Path: key.Path} //nolint:gosec // enums
	copy(content.PublicKey[:], key.PublicKey)
	copy(content.ChainCode[:], key.ChainCode)

	msg, err := content.Message()
	if err != nil {
		return err
	}
	if err := attest.Verify(identity, msg, key.Signature); err != nil {
		return fmt.Errorf("%w: %s %s", ErrBadAccountKey, key.Chain, key.AddressType)
	}
	return nil
}

// AccountKey converts and verifies an account key from dv-signer. ok is false for a chain
// processing has no account keys for (TON).
func AccountKey(identity ed25519.PublicKey, keyID string, pk *signerv1.AccountPublicKey) (signer.AccountKey, bool, error) {
	chain, ok := AccountChain(pk.GetChain())
	if !ok {
		return signer.AccountKey{}, false, nil
	}
	addressType, ok := AddressTypeString(pk.GetAddressType())
	if !ok {
		return signer.AccountKey{}, false, fmt.Errorf("unknown address type %s", pk.GetAddressType())
	}
	if pk.GetKeyId() != keyID {
		return signer.AccountKey{}, false, fmt.Errorf("account key of %q, expected %q", pk.GetKeyId(), keyID)
	}

	key := signer.AccountKey{
		AccountKey: walletsdk.AccountKey{
			Chain:       chain,
			AddressType: addressType,
			Path:        pk.GetPath(),
			PublicKey:   pk.GetPublicKey(),
			ChainCode:   pk.GetChainCode(),
		},
		KeyID:     pk.GetKeyId(),
		Signature: pk.GetSignature(),
	}
	if err := VerifyAccountKey(identity, key); err != nil {
		return signer.AccountKey{}, false, err
	}

	return key, true, nil
}
