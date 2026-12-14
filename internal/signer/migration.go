package signer

import (
	"context"

	"github.com/google/uuid"

	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

// Migration is an owner created before dv-signer: its mnemonic is in processing and moves
// into dv-signer as is. The caller owns the secrets and zeroes them.
type Migration struct {
	OwnerID uuid.UUID
	// Mnemonic and Passphrase are the stored ones, byte for byte: a normalized mnemonic
	// could be another seed and the issued addresses would change.
	Mnemonic, Passphrase []byte
	// TOTPSecret is the raw secret of a confirmed authenticator, nil when there is none.
	TOTPSecret []byte
	// Wallets are the hot and processing wallets; dv-signer re-derives them.
	Wallets []MigratedWallet
	// Cold are the active cold wallet addresses per blockchain; dv-signer attests them as
	// is (version 1, active immediately).
	Cold map[wconstants.BlockchainType][]string
}

// MigratedWallet is an address issued by processing.
type MigratedWallet struct {
	Blockchain wconstants.BlockchainType
	Address    string
	Sequence   uint32
	Processing bool
}

// MigrationResult is what dv-signer stored for a migrated owner.
type MigrationResult struct {
	KeyID string
	// AlreadyImported: the owner was migrated before (automatically or by the operator).
	AlreadyImported bool
	// Keys are the signed account keys of KeyID, verified with the identity key.
	Keys []AccountKey
	// ColdLists are the attested cold lists, verified with the identity key.
	ColdLists []*ColdList
}

// Migrator moves owners created before dv-signer into it (dv-signer MigrateOwner).
type Migrator interface {
	MigrateOwner(ctx context.Context, m Migration) (MigrationResult, error)
}

// KeyReader reads the signed account keys of a dv-signer key (verified with the identity key).
type KeyReader interface {
	AccountKeysOf(ctx context.Context, keyID string) ([]AccountKey, error)
}
