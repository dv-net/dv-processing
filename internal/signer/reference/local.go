// Package reference signs from a mnemonic in-process, the way processing did before
// dv-signer. Processing does not use it: it is the reference the tests compare
// dv-signer's signatures with. Never wire it into the services.
package reference

import (
	"context"
	"crypto/sha256"
	"fmt"

	"github.com/dv-net/dv-processing/internal/models"
	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/pkg/encryption"
	"github.com/dv-net/dv-processing/pkg/walletsdk"
	"github.com/dv-net/dv-processing/pkg/walletsdk/evm"
	"github.com/dv-net/dv-processing/pkg/walletsdk/tron"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/fbsobreira/gotron-sdk/pkg/proto/core"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
)

// Owners reads owners with their mnemonics.
type Owners interface {
	GetByID(ctx context.Context, id uuid.UUID) (*models.Owner, error)
}

type Signer struct {
	owners         Owners
	seedEncryption bool
	sdk            *walletsdk.SDK
}

var _ signer.Signer = (*Signer)(nil)

// New returns the local signer. sdk holds the network parameters of BTC-like chains.
func New(owners Owners, seedEncryption bool, sdk *walletsdk.SDK) *Signer {
	return &Signer{owners: owners, seedEncryption: seedEncryption, sdk: sdk}
}

// SignEVM implements signer.Signer.
func (s *Signer) SignEVM(ctx context.Context, req signer.EVMRequest) (*types.Transaction, error) {
	if req.Tx == nil {
		return nil, fmt.Errorf("sign evm: empty transaction")
	}

	chainID := req.Tx.ChainId()
	if chainID == nil || chainID.Sign() <= 0 {
		return nil, fmt.Errorf("sign evm: transaction without chain id")
	}

	mnemonic, passphrase, err := s.ownerSeed(ctx, req.OwnerID)
	if err != nil {
		return nil, err
	}

	address, priv, _, err := evm.WalletPubKeyHash(mnemonic, passphrase, req.Sequence)
	if err != nil {
		return nil, fmt.Errorf("sign evm: derive key: %w", err)
	}

	if common.HexToAddress(address) != req.From {
		return nil, fmt.Errorf("sign evm: %w", signer.ErrSenderMismatch)
	}

	signedTx, err := types.SignTx(req.Tx, types.LatestSignerForChainID(chainID), priv)
	if err != nil {
		return nil, fmt.Errorf("sign evm: %w", err)
	}

	return signedTx, nil
}

// SignTron implements signer.Signer.
func (s *Signer) SignTron(ctx context.Context, req signer.TronRequest) (*core.Transaction, error) {
	if req.Tx == nil || req.Tx.GetRawData() == nil {
		return nil, fmt.Errorf("sign tron: empty transaction")
	}

	mnemonic, passphrase, err := s.ownerSeed(ctx, req.OwnerID)
	if err != nil {
		return nil, err
	}

	address, priv, _, err := tron.WalletPubKeyHash(mnemonic, passphrase, req.Sequence)
	if err != nil {
		return nil, fmt.Errorf("sign tron: derive key: %w", err)
	}

	if address != req.From {
		return nil, fmt.Errorf("sign tron: %w", signer.ErrSenderMismatch)
	}

	rawData, err := proto.Marshal(req.Tx.GetRawData())
	if err != nil {
		return nil, fmt.Errorf("sign tron: marshal raw data: %w", err)
	}

	hash := sha256.Sum256(rawData)

	signature, err := crypto.Sign(hash[:], priv)
	if err != nil {
		return nil, fmt.Errorf("sign tron: %w", err)
	}

	signed, ok := proto.Clone(req.Tx).(*core.Transaction)
	if !ok {
		return nil, fmt.Errorf("sign tron: clone transaction")
	}
	signed.Signature = append(signed.Signature, signature)

	return signed, nil
}

func (s *Signer) ownerSeed(ctx context.Context, ownerID uuid.UUID) (mnemonic, passphrase string, err error) {
	owner, err := s.owners.GetByID(ctx, ownerID)
	if err != nil {
		return "", "", fmt.Errorf("get owner: %w", err)
	}

	mnemonic = owner.Mnemonic
	if s.seedEncryption {
		mnemonic, err = encryption.Decrypt(mnemonic, owner.ID.String())
		if err != nil {
			return "", "", fmt.Errorf("decrypt mnemonic: %w", err)
		}
	}

	return mnemonic, owner.PassPhrase.String, nil
}
