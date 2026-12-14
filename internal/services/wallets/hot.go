package wallets

import (
	"context"
	"errors"
	"fmt"

	"github.com/dv-net/dv-processing/internal/config"
	"github.com/dv-net/dv-processing/internal/dispatcher"
	"github.com/dv-net/dv-processing/pkg/walletsdk"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"

	"github.com/dv-net/dv-processing/internal/models"
	"github.com/dv-net/dv-processing/internal/store"
	"github.com/dv-net/dv-processing/internal/store/repos"
	"github.com/dv-net/dv-processing/internal/store/repos/repo_wallets"
	"github.com/dv-net/dv-processing/internal/store/repos/repo_wallets_hot"
	"github.com/dv-net/dv-processing/internal/store/storecmn"
	"github.com/go-playground/validator/v10"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type HotWallets struct {
	config    *config.Config
	publisher dispatcher.IService
	store     store.IStore
	validator *validator.Validate
	keys      *AccountKeys
}

func newHotWallets(
	conf *config.Config,
	store store.IStore,
	validator *validator.Validate,
	keys *AccountKeys,
	publisher dispatcher.IService,
) *HotWallets {
	return &HotWallets{
		config:    conf,
		store:     store,
		validator: validator,
		keys:      keys,
		publisher: publisher,
	}
}

type CreateHotWalletParams struct {
	OwnerID          uuid.UUID                 `validate:"required,uuid4"`
	Blockchain       wconstants.BlockchainType `validate:"required"`
	AddressType      string
	ExternalWalletID string `validate:"required"`
}

// Create creates a hot wallet.
//
// The sequence is allocated from owner_sequences in the same transaction as the insert:
// the counter row stays locked until commit, so concurrent creations for the same owner
// and blockchain get different sequences and see each other's wallets.
func (s *HotWallets) Create(ctx context.Context, params CreateHotWalletParams, opts ...repos.Option) (*models.HotWallet, error) {
	var (
		newItem *models.HotWallet
		created bool
	)
	create := func(tx pgx.Tx) error {
		var err error
		newItem, created, err = s.create(ctx, tx, params)
		return err
	}

	var err error
	if tx := repos.TxFrom(opts...); tx != nil {
		err = create(tx)
	} else {
		err = pgx.BeginTxFunc(ctx, s.store.PSQLConn(), pgx.TxOptions{}, create)
	}
	if err != nil {
		return nil, err
	}

	if !created {
		return newItem, nil
	}

	s.store.Cache().HotWallets().Store(cacherKey(params.Blockchain, newItem.Address), newItem)

	// publish new hot wallet created event
	go func() {
		s.publisher.CreatedHotWalletDispatcher().Publish(newItem)
	}()

	return newItem, nil
}

// create allocates a sequence and inserts the wallet in tx. If a concurrent request has already
// created an active wallet for the same external id, it returns that wallet and created=false.
func (s *HotWallets) create(ctx context.Context, tx pgx.Tx, params CreateHotWalletParams) (*models.HotWallet, bool, error) {
	txOpt := repos.WithTx(tx)

	// EVM blockchains share one address per external wallet: reuse the sequence and address
	// of the same external wallet in another EVM blockchain.
	var existsEVM *models.HotWallet
	if params.Blockchain.IsEVM() {
		existsEVMAddresses, err := s.store.Wallets().Hot(txOpt).FindEVMByExternalID(ctx,
			params.ExternalWalletID,
			wconstants.EVMBlockchains().Strings(),
			params.OwnerID,
		)
		if err != nil {
			return nil, false, fmt.Errorf("find evm address by external id: %w", err)
		}

		if len(existsEVMAddresses) > 0 {
			existsEVM = existsEVMAddresses[0]
		}
	}

	// the account key is fetched before the counter lock: it may ask the signer
	var accountKey walletsdk.AccountKey
	if existsEVM == nil {
		var err error
		accountKey, err = s.keys.Key(ctx, tx, params.OwnerID, params.Blockchain, params.AddressType)
		if err != nil {
			return nil, false, fmt.Errorf("get account key: %w", err)
		}
	}

	// take the counter lock of (owner, blockchain): reserve the reused sequence or allocate the next one
	var sequence int32
	if existsEVM != nil {
		sequence = existsEVM.Sequence
		if err := s.store.Wallets().Common(txOpt).ReserveSequence(ctx, repo_wallets.ReserveSequenceParams{
			OwnerID:    params.OwnerID,
			Blockchain: params.Blockchain,
			Sequence:   sequence,
		}); err != nil {
			return nil, false, fmt.Errorf("reserve sequence of %s: %w", params.Blockchain.String(), err)
		}
	} else {
		var err error
		sequence, err = s.store.Wallets().Common(txOpt).NextSequence(ctx, params.OwnerID, params.Blockchain)
		if err != nil {
			return nil, false, fmt.Errorf("get sequence of %s: %w", params.Blockchain.String(), err)
		}
	}

	// under the lock: a concurrent request may have created the wallet already
	isDirty := false
	exists, err := s.store.Wallets().Hot(txOpt).Find(ctx, FindHotWalletsParams{
		OwnerID:          &params.OwnerID,
		Blockchain:       &params.Blockchain,
		ExternalWalletID: &params.ExternalWalletID,
		IsDirty:          &isDirty,
	})
	if err != nil {
		return nil, false, fmt.Errorf("find hot wallets: %w", err)
	}

	for _, wallet := range exists.Items {
		if wallet.IsActive {
			return wallet, false, nil
		}
	}

	var address string
	if existsEVM != nil {
		address = existsEVM.Address
	} else {
		// derive the address from the owner's account key: no seed in processing
		address, err = s.keys.sdk.AddressFromAccount(params.Blockchain, accountKey, uint32(sequence)) //nolint:gosec
		if err != nil {
			return nil, false, fmt.Errorf("generate adresses: %w", err)
		}
	}

	createParams := repo_wallets_hot.CreateParams{
		Blockchain:       params.Blockchain,
		Address:          address,
		OwnerID:          params.OwnerID,
		ExternalWalletID: params.ExternalWalletID,
		Sequence:         sequence,
		IsActive:         true,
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

	newItem, err := s.store.Wallets().Hot(txOpt).Create(ctx, createParams)
	if err != nil {
		return nil, false, err
	}

	return newItem, true, nil
}

// Get returns the hot wallet by ownerID, blockchain and address.
func (s *HotWallets) Get(ctx context.Context, ownerID uuid.UUID, blockchain wconstants.BlockchainType, address string) (*models.HotWallet, error) {
	if ownerID == uuid.Nil {
		return nil, storecmn.ErrEmptyID
	}

	if !blockchain.Valid() {
		return nil, fmt.Errorf("invalid blockchain: %s", blockchain.String())
	}

	if address == "" {
		return nil, storecmn.ErrEmptyAddress
	}

	return s.store.Wallets().Hot().Get(ctx, ownerID, blockchain, address)
}

// GetAllByOwnerID returns all hot wallets for the owner.
func (s *HotWallets) GetAllByOwnerID(ctx context.Context, ownerID uuid.UUID) ([]*models.HotWallet, error) {
	return s.store.Wallets().Hot().GetAllByOwnerID(ctx, ownerID)
}

type FindHotWalletsParams = repo_wallets_hot.FindParams

// Find returns hot wallets filtered by params.
func (s *HotWallets) Find(ctx context.Context, params FindHotWalletsParams) (*storecmn.FindResponse[*models.HotWallet], error) {
	return s.store.Wallets().Hot().Find(ctx, params)
}

// MarkDirty marks the hot wallet as dirty.
func (s *HotWallets) MarkDirty(ctx context.Context, ownerID uuid.UUID, blockchain wconstants.BlockchainType, address string) error {
	if ownerID == uuid.Nil {
		return storecmn.ErrEmptyID
	}

	if !blockchain.Valid() {
		return fmt.Errorf("invalid blockchain: %s", blockchain.String())
	}

	if address == "" {
		return storecmn.ErrEmptyAddress
	}

	// check if wallet exists
	exists, err := s.store.Wallets().Hot().Exist(ctx, address, blockchain, ownerID)
	if err != nil {
		return fmt.Errorf("check if wallet exists: %w", err)
	}

	if !exists {
		return storecmn.ErrNotFound
	}

	return s.store.Wallets().Hot().MarkDirty(ctx, blockchain, address, ownerID)
}

// ActivateWallet activates the hot wallet.
func (s *HotWallets) ActivateWallet(ctx context.Context, ownerID uuid.UUID, blockchain wconstants.BlockchainType, address string, opts ...repos.Option) error {
	if ownerID == uuid.Nil {
		return storecmn.ErrEmptyID
	}

	if !blockchain.Valid() {
		return fmt.Errorf("invalid blockchain: %s", blockchain.String())
	}

	if address == "" {
		return storecmn.ErrEmptyAddress
	}

	return s.store.Wallets().Hot(opts...).ActivateWallet(ctx, blockchain, address, ownerID)
}

// GetByBlockchainAndAddress returns a hot wallet by blockchain and address.
func (s *HotWallets) GetByBlockchainAndAddress(ctx context.Context, blockchain wconstants.BlockchainType, address string) (*models.HotWallet, error) {
	if !blockchain.Valid() {
		return nil, fmt.Errorf("invalid blockchain: %s", blockchain)
	}

	if address == "" {
		return nil, storecmn.ErrEmptyAddress
	}

	data, err := s.store.Wallets().Hot().GetByBlockchainAndAddress(ctx, blockchain, address)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, storecmn.ErrNotFound
		}
		return nil, err
	}

	return data, nil
}

// GetAll returns all hot wallets
func (s *HotWallets) GetAll(ctx context.Context) ([]*models.HotWallet, error) {
	res, err := s.store.Wallets().Hot().GetAll(ctx)
	if err != nil {
		return nil, fmt.Errorf("fetch all hot wallets: %w", err)
	}

	return res, nil
}
