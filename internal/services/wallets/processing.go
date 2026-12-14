package wallets

import (
	"context"
	"errors"
	"fmt"

	"github.com/dv-net/dv-processing/internal/config"
	"github.com/dv-net/dv-processing/internal/models"
	"github.com/dv-net/dv-processing/internal/store"
	"github.com/dv-net/dv-processing/internal/store/repos"
	"github.com/dv-net/dv-processing/internal/store/repos/repo_wallets"
	"github.com/dv-net/dv-processing/internal/store/repos/repo_wallets_processing"
	"github.com/dv-net/dv-processing/internal/store/storecmn"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	"github.com/go-playground/validator/v10"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type ProcessingWallets struct {
	config    *config.Config
	store     store.IStore
	validator *validator.Validate
	keys      *AccountKeys
}

func newProcessingWallets(
	conf *config.Config,
	store store.IStore,
	validator *validator.Validate,
	keys *AccountKeys,
) *ProcessingWallets {
	return &ProcessingWallets{
		config:    conf,
		store:     store,
		validator: validator,
		keys:      keys,
	}
}

type CreateProcessingWalletParams struct {
	OwnerID    uuid.UUID
	Blockchain wconstants.BlockchainType
	// BoundAtKeyCreation: the owner is created in this transaction and its dv-signer key
	// was created with the processing wallets at sequence 0 (signer.Signer.CreateKey), so
	// the wallet is not registered again (the link of the key is not committed yet). Any
	// other sequence is an error. EVM networks not enabled at creation are bound at the
	// next start (SyncProcessingWallets).
	BoundAtKeyCreation bool
}

// Validate validates the CreateProcessingWalletParams fields.
func (p CreateProcessingWalletParams) Validate() error {
	if p.OwnerID == uuid.Nil {
		return storecmn.ErrEmptyID
	}

	if !p.Blockchain.Valid() {
		return fmt.Errorf("invalid blockchain: %s", p.Blockchain.String())
	}

	return nil
}

// Create creates a processing wallet.
//
// The sequence is allocated from owner_sequences in the same transaction as the insert
// (see HotWallets.Create). If the wallet of this owner and blockchain already exists
// (a concurrent backfill), it is returned as is.
func (s *ProcessingWallets) Create(ctx context.Context, params CreateProcessingWalletParams, opts ...repos.Option) (*models.ProcessingWallet, error) {
	if err := params.Validate(); err != nil {
		return nil, fmt.Errorf("validation error: %w", err)
	}

	addressType, err := AddressTypeByBlockchain(params.Blockchain)
	if err != nil {
		return nil, fmt.Errorf("get address type: %w", err)
	}

	var (
		newItem *models.ProcessingWallet
		created bool
	)
	create := func(tx pgx.Tx) error {
		var err error
		newItem, created, err = s.create(ctx, tx, params, addressType)
		return err
	}

	if tx := repos.TxFrom(opts...); tx != nil {
		err = create(tx)
	} else {
		err = pgx.BeginTxFunc(ctx, s.store.PSQLConn(), pgx.TxOptions{}, create)
	}
	if err != nil {
		return nil, err
	}

	if created {
		s.store.Cache().ProcessingWallets().Store(cacherKey(params.Blockchain, newItem.Address), newItem)
	}

	return newItem, nil
}

func (s *ProcessingWallets) create(
	ctx context.Context,
	tx pgx.Tx,
	params CreateProcessingWalletParams,
	addressType string,
) (*models.ProcessingWallet, bool, error) {
	txOpt := repos.WithTx(tx)

	// the account key is fetched before the counter lock: it may ask the signer
	accountKey, err := s.keys.Key(ctx, tx, params.OwnerID, params.Blockchain, addressType)
	if err != nil {
		return nil, false, fmt.Errorf("get account key: %w", err)
	}

	// allocate the sequence; the counter row stays locked until the transaction ends
	sequence, err := s.store.Wallets().Common(txOpt).NextSequence(ctx, params.OwnerID, params.Blockchain)
	if err != nil {
		return nil, false, fmt.Errorf("get sequence of %s: %w", params.Blockchain.String(), err)
	}

	// under the lock: one processing wallet per owner and blockchain
	exists, err := s.store.Wallets().Processing(txOpt).GetByBlockchain(ctx, params.OwnerID, params.Blockchain)
	if err == nil {
		return exists, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, false, fmt.Errorf("get processing wallet: %w", err)
	}

	// derive the address from the owner's account key: no seed in processing
	address, err := s.keys.sdk.AddressFromAccount(params.Blockchain, accountKey, uint32(sequence)) //nolint:gosec
	if err != nil {
		return nil, false, fmt.Errorf("generate adresses: %w", err)
	}

	createParams := repo_wallets_processing.CreateParams{
		Blockchain: params.Blockchain,
		Address:    address,
		OwnerID:    params.OwnerID,
		Sequence:   sequence,
		IsActive:   true,
	}

	// check if address is already taken by another owner
	isTaken, err := s.store.Wallets().Processing(txOpt).IsTakenByAnotherOwner(ctx, params.OwnerID, address)
	if err != nil {
		return nil, false, fmt.Errorf("check if exists: %w", err)
	}

	// there is a very huge kostyl' here, I resisted but the forces from outside turned out to be stronger
	if isTaken {
		return nil, false, fmt.Errorf("internal error, try again later")
	}

	// validate create params
	if err := s.validator.Struct(createParams); err != nil {
		return nil, false, fmt.Errorf("validation error: %w", err)
	}

	if err := s.store.Wallets().Common(txOpt).RegisterSequence(ctx, repo_wallets.RegisterSequenceParams{
		OwnerID:    params.OwnerID,
		Blockchain: params.Blockchain,
		Sequence:   sequence,
	}); err != nil {
		return nil, false, fmt.Errorf("register sequence %d of %s: %w", sequence, params.Blockchain.String(), err)
	}

	newItem, err := s.store.Wallets().Processing(txOpt).Create(ctx, createParams)
	if err != nil {
		return nil, false, err
	}

	// dv-signer allows payouts only from the registered processing wallet; in the same
	// transaction, so a wallet the signer does not know is not created
	if params.BoundAtKeyCreation {
		if sequence != 0 {
			return nil, false, fmt.Errorf("processing wallet of %s of a new owner has sequence %d, the key was bound at 0", params.Blockchain, sequence)
		}
	} else if err := s.keys.signer.RegisterProcessingWallet(ctx, params.OwnerID, params.Blockchain, uint32(sequence)); err != nil { //nolint:gosec
		return nil, false, fmt.Errorf("register processing wallet in the signer: %w", err)
	}

	return newItem, true, nil
}

type FindProcessingWalletsParams = repo_wallets_processing.FindParams

// Find returns processing wallets filtered by params.
func (s *ProcessingWallets) Find(ctx context.Context, params FindProcessingWalletsParams) (*storecmn.FindResponse[*models.ProcessingWallet], error) {
	return s.store.Wallets().Processing().Find(ctx, params)
}

// Get returns the processing wallet by blockchain and address.
func (s *ProcessingWallets) Get(ctx context.Context, blockchain wconstants.BlockchainType, address string) (*models.ProcessingWallet, error) {
	if !blockchain.Valid() {
		return nil, fmt.Errorf("invalid blockchain: %s", blockchain.String())
	}

	if address == "" {
		return nil, storecmn.ErrEmptyAddress
	}

	return s.store.Wallets().Processing().Get(ctx, blockchain, address)
}

// GetByOwnerID returns the processing wallet by ownerID, blockchain and address.
func (s *ProcessingWallets) GetByOwnerID(ctx context.Context, ownerID uuid.UUID, blockchain wconstants.BlockchainType, address string) (*models.ProcessingWallet, error) {
	if ownerID == uuid.Nil {
		return nil, storecmn.ErrEmptyID
	}

	if !blockchain.Valid() {
		return nil, fmt.Errorf("invalid blockchain: %s", blockchain.String())
	}

	if address == "" {
		return nil, storecmn.ErrEmptyAddress
	}

	return s.store.Wallets().Processing().GetByOwnerID(ctx, ownerID, blockchain, address)
}

// GetAllByOwnerID returns all processing wallets for the owner.
func (s *ProcessingWallets) GetAllByOwnerID(ctx context.Context, ownerID uuid.UUID) ([]*models.ProcessingWallet, error) {
	if ownerID == uuid.Nil {
		return nil, storecmn.ErrEmptyID
	}
	return s.store.Wallets().Processing().GetAllByOwnerID(ctx, ownerID)
}

// GetByBlockchain
func (s *ProcessingWallets) GetByBlockchain(ctx context.Context, ownerID uuid.UUID, blockchain wconstants.BlockchainType) (*models.ProcessingWallet, error) {
	if ownerID == uuid.Nil {
		return nil, storecmn.ErrEmptyID
	}

	if !blockchain.Valid() {
		return nil, fmt.Errorf("invalid blockchain: %s", blockchain.String())
	}

	data, err := s.store.Wallets().Processing().GetByBlockchain(ctx, ownerID, blockchain)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, storecmn.ErrNotFound
		}
		return nil, err
	}

	return data, nil
}

// GetByBlockchainAndAddress returns a processing wallet by blockchain and address.
func (s *ProcessingWallets) GetByBlockchainAndAddress(ctx context.Context, blockchain wconstants.BlockchainType, address string) (*models.ProcessingWallet, error) {
	if !blockchain.Valid() {
		return nil, fmt.Errorf("invalid blockchain: %s", blockchain)
	}

	if address == "" {
		return nil, storecmn.ErrEmptyAddress
	}

	data, err := s.store.Wallets().Processing().GetByBlockchainAndAddress(ctx, blockchain, address)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, storecmn.ErrNotFound
		}
		return nil, err
	}

	return data, nil
}

// GetAllNotCreatedWallets returns all not created wallets.
func (s *ProcessingWallets) GetAllNotCreatedWallets(ctx context.Context) ([]*repo_wallets_processing.GetAllNotCreatedWalletsRow, error) {
	return s.store.Wallets().Processing().GetAllNotCreatedWallets(ctx, wconstants.AllBlockchains.Strings())
}

func (s *ProcessingWallets) checkNotCreatedWallets(ctx context.Context) (int, error) {
	notCreatedWallets, err := s.GetAllNotCreatedWallets(ctx)
	if err != nil {
		return 0, fmt.Errorf("get all not created wallets: %w", err)
	}

	for _, wallet := range notCreatedWallets {
		blockchain := wconstants.BlockchainType(wallet.Blockchain)
		if !blockchain.Valid() {
			return 0, fmt.Errorf("invalid blockchain: %s", wallet.Blockchain)
		}

		if _, err := s.Create(ctx, CreateProcessingWalletParams{
			OwnerID:    wallet.OwnerID,
			Blockchain: blockchain,
		}); err != nil {
			return 0, fmt.Errorf("create wallet for owner %s and blockchain %s: %w", wallet.OwnerID, wallet.Blockchain, err)
		}
	}

	return len(notCreatedWallets), nil
}
