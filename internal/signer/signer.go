package signer

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dv-net/dv-processing/pkg/walletsdk"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/fbsobreira/gotron-sdk/pkg/proto/core"
	"github.com/google/uuid"
)

// Signer signs transactions of owners' wallets.
type Signer interface {
	Transactions
	Addresses

	// CreateKey hands a new owner's mnemonic to the signer and returns the account keys.
	// The owner row may not be committed yet: the signer must not look it up.
	CreateKey(ctx context.Context, req CreateKeyRequest) (CreatedKey, error)
	// ImportKey returns the current import key of the signer, its identity signature
	// verified: clients seal the mnemonic of a new owner to it (CreateKeyRequest.Sealed).
	ImportKey(ctx context.Context) (ImportKey, error)
	// RegisterProcessingWallet tells the signer the sequence of the owner's processing wallet
	// in the blockchain (write-once): payouts from it are allowed to any address.
	RegisterProcessingWallet(ctx context.Context, ownerID uuid.UUID, blockchain wconstants.BlockchainType, sequence uint32) error
	// SyncProcessingWallets registers the processing wallets (blockchain -> sequence) the
	// signer does not know yet, e.g. of an EVM network enabled after the owner was created,
	// and returns how many it registered. A known one with another sequence is an error.
	SyncProcessingWallets(ctx context.Context, ownerID uuid.UUID, sequences map[wconstants.BlockchainType]uint32) (int, error)

	// Ready checks that the owner's signer can sign now: ErrLocked when its vault is
	// locked, ErrUnavailable when it can not be reached. New transfers are refused on
	// it; transfers already in progress wait for the signer instead.
	Ready(ctx context.Context, ownerID uuid.UUID) error

	// SecondFactor returns the owner's TOTP kept in dv-signer (ErrNoKey for an owner
	// that is not migrated).
	SecondFactor(ctx context.Context, ownerID uuid.UUID) (SecondFactor, error)
}

// Transactions signs transactions of the blockchains.
type Transactions interface {
	// SignEVM signs an EVM transaction. The transaction must carry its chain id.
	SignEVM(ctx context.Context, req EVMRequest) (*types.Transaction, error)
	// SignTron signs a Tron transaction built by the node and returns a copy with
	// the signature appended. The signature covers sha256 of the serialized raw_data.
	SignTron(ctx context.Context, req TronRequest) (*core.Transaction, error)
	// SignBitcoinLike signs a BTC, LTC, BCH or DOGE transaction and returns it serialized.
	SignBitcoinLike(ctx context.Context, req BitcoinLikeRequest) ([]byte, error)
	// SignTON signs the body of a wallet v5r1 message and returns the BoC of the external
	// message, ready to send. Callers check it with ton.CheckSigned.
	SignTON(ctx context.Context, req TONRequest) ([]byte, error)
}

// Addresses gives processing what it issues the owners' addresses from.
type Addresses interface {
	// AccountKeys returns the public account keys of the owner: processing derives the
	// owner's addresses from them without the seed.
	AccountKeys(ctx context.Context, ownerID uuid.UUID) ([]AccountKey, error)
	// DeriveAddresses returns the addresses of a blockchain without account keys (TON): the
	// signer derives each from the seed, so it must be reachable and unlocked.
	DeriveAddresses(ctx context.Context, req DeriveRequest) ([]DerivedAddress, error)
}

// AccountKey is a public account key of an owner (change-level node m/purpose'/coin'/0'/0).
// dv-signer sets KeyID and Signature (Ed25519 by its identity key, checked by processing
// against the identity key from the config).
type AccountKey struct {
	walletsdk.AccountKey
	KeyID     string
	Signature []byte
}

// DeriveRequest asks for the addresses of an owner's sequences in a blockchain.
type DeriveRequest struct {
	OwnerID uuid.UUID
	// KeyID is the dv-signer key of the owner. It is given by the caller, as the link of an
	// owner that is being created or migrated is not committed yet.
	KeyID      string
	Blockchain wconstants.BlockchainType
	Sequences  []uint32
}

// DerivedAddress is an address derived by the signer, in the order of the request.
type DerivedAddress struct {
	Address   string
	PublicKey []byte
}

// CreateKeyRequest gives the mnemonic of a new owner to the signer.
// Either Sealed (sealed by the client to the import key, processing never sees the
// mnemonic) or Mnemonic and Passphrase (sealed by processing).
type CreateKeyRequest struct {
	OwnerID    uuid.UUID
	Sealed     *SealedMnemonic
	Mnemonic   string
	Passphrase string
}

// SealedMnemonic is a signer.v1.ImportPayload sealed with dv-signer pkg/importseal to
// the import key ImportKeyID, for the owner CreateKeyRequest.OwnerID.
type SealedMnemonic struct {
	ImportKeyID     string
	EncapsulatedKey []byte
	Blob            []byte
}

// CreatedKey is what the signer made of a new owner's mnemonic.
type CreatedKey struct {
	Keys []AccountKey
	// MasterFingerprint is the BIP32 master key fingerprint (hex, 4 bytes): the client
	// that sealed the mnemonic compares it with its own.
	MasterFingerprint string
}

// ImportKey is an X25519 key of the signer for sealing mnemonics (dv-signer pkg/importseal),
// signed by its identity key (dv-signer pkg/attest ImportKey).
type ImportKey struct {
	ID        string
	PublicKey []byte
	ExpiresAt time.Time
	Signature []byte
	// Identity is the identity public key of the signer from the config, the one the
	// signature was checked with.
	Identity []byte
}

// Purpose is why a transaction is signed. dv-signer applies its policy by purpose.
type Purpose int

const (
	PurposeUnspecified Purpose = iota
	// PurposeSweep: deposit (hot) address -> owner's processing/hot address.
	PurposeSweep
	// PurposeGasTopUp: processing address -> deposit address, native coin for fees.
	PurposeGasTopUp
	// PurposeWithdrawal: owner -> external address, approved by 2FA.
	PurposeWithdrawal
	// PurposeResourceDelegate: Tron, freeze/delegate resources.
	PurposeResourceDelegate
	// PurposeResourceReclaim: Tron, undelegate/reclaim resources.
	PurposeResourceReclaim
	// PurposeRescue: refund of a token not in the token registry.
	PurposeRescue
	// PurposeColdTransfer: hot -> owner's cold wallet without 2FA.
	PurposeColdTransfer
	// PurposePayout: processing wallet -> any external address.
	PurposePayout
	// PurposeRefund: hot -> the sender of a deposit, without TOTP. dv-signer proves the
	// sender of BTC-like deposits (Context.RefundSourceTx) and rate limits EVM and Tron.
	PurposeRefund
)

func (p Purpose) String() string {
	switch p {
	case PurposeSweep:
		return "sweep"
	case PurposeGasTopUp:
		return "gas_topup"
	case PurposeWithdrawal:
		return "withdrawal"
	case PurposeResourceDelegate:
		return "resource_delegate"
	case PurposeResourceReclaim:
		return "resource_reclaim"
	case PurposeRescue:
		return "rescue"
	case PurposeColdTransfer:
		return "cold_transfer"
	case PurposePayout:
		return "payout"
	case PurposeRefund:
		return "refund"
	default:
		return "unspecified"
	}
}

// Derivation identifies an address of the owner by its derivation.
type Derivation struct {
	Blockchain  wconstants.BlockchainType
	AddressType string
	Sequence    uint32
}

// Context is common to every sign request.
type Context struct {
	OwnerID          uuid.UUID
	RequestID        string
	Purpose          Purpose
	OwnedDestination *Derivation
	// ColdList is the owner's attested cold wallet list of the blockchain, presented for
	// transfers from a hot wallet to a cold or processing wallet. Only dv-signer uses it.
	ColdList *ColdList
	// RefundSourceTx is the txid of the refunded deposit (PurposeRefund, BTC-like):
	// dv-signer checks that the refund spends it and pays its sender.
	RefundSourceTx string
}

// EVMRequest asks to sign an EVM transaction.
type EVMRequest struct {
	Context
	From     common.Address
	Sequence uint32
	Tx       *types.Transaction
}

// TronRequest asks to sign a Tron transaction.
type TronRequest struct {
	Context
	From     string
	Sequence uint32
	Tx       *core.Transaction
}

// TONRequest asks to sign a message of a TON wallet v5r1.
type TONRequest struct {
	Context
	From     string
	Sequence uint32
	// UnsignedBody is the BoC of the message body built by ton.Transfer.
	UnsignedBody []byte
}

// BitcoinLikeInput describes an input of a BTC-like transaction, in the order of the inputs.
type BitcoinLikeInput struct {
	// Derivation of the key that spends the input; AddressType is the walletsdk address type.
	Derivation Derivation
	// Amount of the previous output, in satoshi.
	Amount int64
	// PkScript of the previous output: the signer refuses if the key's script differs.
	PkScript []byte
}

// BitcoinLikeRequest asks to sign a BTC-like transaction.
type BitcoinLikeRequest struct {
	Context
	Blockchain wconstants.BlockchainType
	// UnsignedTx is the serialized transaction without signature scripts and witnesses.
	UnsignedTx []byte
	Inputs     []BitcoinLikeInput
	// Outputs has one entry per output of UnsignedTx, in order.
	Outputs []BitcoinLikeOutput
	// FetchPrevTx returns the serialized transaction of a previous output (txid in the
	// explorer order). dv-signer needs it for P2PKH inputs on BTC, LTC and DOGE, whose
	// signatures do not commit to the amount.
	FetchPrevTx func(ctx context.Context, txid string) ([]byte, error)
}

// BitcoinLikeOutput is the recipient of an output.
type BitcoinLikeOutput struct {
	// Address is the recipient as processing knows it.
	Address string
	// Owned is the owner's derivation of the recipient (change, sweep target), nil for an
	// external recipient. dv-signer derives the address itself.
	Owned *Derivation
}

var (
	// ErrUnavailable means the signer can not sign now (locked, unreachable, overloaded):
	// the same request may succeed later.
	ErrUnavailable = errors.New("signer: unavailable")
	// ErrLocked means the signer's vault is locked (or not initialized) until an admin
	// unlocks it. It is an ErrUnavailable.
	ErrLocked = fmt.Errorf("%w: vault is locked", ErrUnavailable)
	// ErrPolicyDenied means the signer refused the transaction by its policy: retrying
	// the same request will not help. The error is a *PolicyError.
	ErrPolicyDenied = errors.New("signer: denied by policy")
)

// PolicyError is a refusal by the signer policy.
type PolicyError struct {
	Rule   string
	Detail string
}

func (e *PolicyError) Error() string {
	return "signer: denied by policy: " + e.Rule + ": " + e.Detail
}

func (e *PolicyError) Unwrap() error { return ErrPolicyDenied }

// ErrNoKey means the owner has no dv-signer key: it was created before dv-signer and is
// not migrated yet, nothing signs for it. Processing migrates such owners at start, so
// it is an ErrUnavailable: a transfer in progress waits for the migration.
var ErrNoKey = fmt.Errorf("%w: owner has no dv-signer key", ErrUnavailable)

// ErrSenderMismatch means the key of the requested sequence does not match the expected sender.
var ErrSenderMismatch = errors.New("signer: sender does not match the key")
