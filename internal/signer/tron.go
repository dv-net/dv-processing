package signer

import (
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/ethereum/go-ethereum/crypto"
	"github.com/fbsobreira/gotron-sdk/pkg/address"
	"github.com/fbsobreira/gotron-sdk/pkg/proto/core"
	"google.golang.org/protobuf/proto"
)

// CheckSignedTron checks that signed is unsigned with exactly one signature added,
// made by the key of from over sha256 of raw_data. Callers use it on every result of
// SignTron: the signer must not change what processing built.
func CheckSignedTron(unsigned, signed *core.Transaction, from string) error {
	if signed == nil {
		return errors.New("signer returned an empty transaction")
	}

	if !proto.Equal(unsigned.GetRawData(), signed.GetRawData()) {
		return errors.New("signed transaction differs from the built one")
	}

	if len(signed.GetSignature()) != len(unsigned.GetSignature())+1 {
		return fmt.Errorf("expected one new signature, got %d signatures", len(signed.GetSignature()))
	}

	rawData, err := proto.Marshal(signed.GetRawData())
	if err != nil {
		return fmt.Errorf("marshal raw data: %w", err)
	}

	hash := sha256.Sum256(rawData)

	pub, err := crypto.SigToPub(hash[:], signed.GetSignature()[len(signed.GetSignature())-1])
	if err != nil {
		return fmt.Errorf("recover signer: %w", err)
	}

	if signedBy := address.PubkeyToAddress(*pub).String(); signedBy != from {
		return fmt.Errorf("signed by %s, expected %s", signedBy, from)
	}

	return nil
}
