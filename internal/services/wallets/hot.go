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
	if err := checkWalletsEnabled(s.config, params.Blockchain); err != nil {
		return nil, err
	}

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
	var (
		sequence int32
		address  string
		exists   *models.HotWallet
		err      error
	)
	if params.Blockchain.IsEVM() {
		sequence, address, exists, err = s.allocateEVM(ctx, tx, params)
	} else {
		sequence, address, exists, err = s.allocate(ctx, tx, params)
	}
	if err != nil {
		return nil, false, err
	}
	if exists != nil {
		return exists, false, nil
	}

	txOpt := repos.WithTx(tx)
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

// allocate takes the next sequence of (owner, blockchain) and derives its address. It returns
// the active wallet of the external id instead, if there is one.
func (s *HotWallets) allocate(ctx context.Context, tx pgx.Tx, params CreateHotWalletParams) (int32, string, *models.HotWallet, error) {
	// the account key is fetched before the counter lock: it may ask the signer. TON has none,
	// its address is asked from the signer under the lock, bounded by signer.timeout
	derive, err := s.keys.deriver(ctx, tx, params.OwnerID, params.Blockchain, params.AddressType)
	if err != nil {
		return 0, "", nil, err
	}

	// the counter row stays locked until the transaction ends
	sequence, err := s.store.Wallets().Common(repos.WithTx(tx)).NextSequence(ctx, params.OwnerID, params.Blockchain)
	if err != nil {
		return 0, "", nil, fmt.Errorf("get sequence of %s: %w", params.Blockchain.String(), err)
	}

	// under the lock: a concurrent request may have created the wallet already
	exists, err := s.findActive(ctx, tx, params)
	if err != nil || exists != nil {
		return 0, "", exists, err
	}

	address, err := derive(ctx, sequence)
	if err != nil {
		return 0, "", nil, fmt.Errorf("generate address: %w", err)
	}
	return sequence, address, nil, nil
}

// allocateEVM does the same for EVM blockchains, which share one address per external wallet:
// the sequence and address of the same external wallet in another EVM blockchain are reused.
//
// Every blockchain has its own counter, so a sequence that is next in one of them may be taken
// in another one. Hence creations of one owner are serialized across all EVM blockchains and
// a new sequence is above the counters of all of them: it stays free for the external wallet
// in the blockchains it is created in later, except when a processing wallet takes it. If the
// shared sequence is taken anyway (wallets created before this rule), the wallet gets a new
// one, and its address differs from the other blockchains: two wallets never share an address
// in one blockchain.
func (s *HotWallets) allocateEVM(ctx context.Context, tx pgx.Tx, params CreateHotWalletParams) (int32, string, *models.HotWallet, error) {
	common := s.store.Wallets().Common(repos.WithTx(tx))

	shared, err := s.findEVM(ctx, tx, params)
	if err != nil {
		return 0, "", nil, err
	}

	// the account key is fetched before the lock: it may ask the signer. A wallet with a shared
	// address does not need it, unless the shared sequence is taken.
	var accountKey *walletsdk.AccountKey
	fetchKey := func() error {
		key, err := s.keys.Key(ctx, tx, params.OwnerID, params.Blockchain, params.AddressType)
		if err != nil {
			return fmt.Errorf("get account key: %w", err)
		}
		accountKey = &key
		return nil
	}
	if shared == nil {
		if err := fetchKey(); err != nil {
			return 0, "", nil, err
		}
	}

	if err := common.LockEVMSequences(ctx, params.OwnerID); err != nil {
		return 0, "", nil, fmt.Errorf("lock evm sequences: %w", err)
	}

	// under the lock: concurrent requests may have created the wallet in this or in another
	// EVM blockchain already
	exists, err := s.findActive(ctx, tx, params)
	if err != nil || exists != nil {
		return 0, "", exists, err
	}
	if shared, err = s.findEVM(ctx, tx, params); err != nil {
		return 0, "", nil, err
	}

	if shared != nil {
		// reserve first: it locks the counter row, so a processing wallet can not take the
		// sequence after the check
		if err := s.reserve(ctx, tx, params, shared.Sequence); err != nil {
			return 0, "", nil, err
		}

		used, err := common.IsSequenceUsed(ctx, repo_wallets.IsSequenceUsedParams{
			OwnerID:    params.OwnerID,
			Blockchain: params.Blockchain,
			Sequence:   shared.Sequence,
		})
		if err != nil {
			return 0, "", nil, fmt.Errorf("check sequence %d of %s: %w", shared.Sequence, params.Blockchain.String(), err)
		}
		if !used {
			return shared.Sequence, shared.Address, nil, nil
		}
	}

	if accountKey == nil {
		if err := fetchKey(); err != nil {
			return 0, "", nil, err
		}
	}

	// locks the counter row, see above
	sequence, err := common.NextSequence(ctx, params.OwnerID, params.Blockchain)
	if err != nil {
		return 0, "", nil, fmt.Errorf("get sequence of %s: %w", params.Blockchain.String(), err)
	}
	// the counter of this blockchain is already sequence+1, only the others may raise it
	others := make([]string, 0, len(wconstants.EVMBlockchains()))
	for _, blockchain := range wconstants.EVMBlockchains() {
		if blockchain != params.Blockchain {
			others = append(others, blockchain.String())
		}
	}
	highest, err := common.MaxNextSequence(ctx, params.OwnerID, others)
	if err != nil {
		return 0, "", nil, fmt.Errorf("get highest evm sequence: %w", err)
	}
	if highest > sequence {
		sequence = highest
		if err := s.reserve(ctx, tx, params, sequence); err != nil {
			return 0, "", nil, err
		}
	}

	address, err := s.deriveAddress(params.Blockchain, *accountKey, sequence)
	return sequence, address, nil, err
}

func (s *HotWallets) reserve(ctx context.Context, tx pgx.Tx, params CreateHotWalletParams, sequence int32) error {
	if err := s.store.Wallets().Common(repos.WithTx(tx)).ReserveSequence(ctx, repo_wallets.ReserveSequenceParams{
		OwnerID:    params.OwnerID,
		Blockchain: params.Blockchain,
		Sequence:   sequence,
	}); err != nil {
		return fmt.Errorf("reserve sequence of %s: %w", params.Blockchain.String(), err)
	}
	return nil
}

// findEVM returns the active wallet of the external id in any EVM blockchain, nil if none.
func (s *HotWallets) findEVM(ctx context.Context, tx pgx.Tx, params CreateHotWalletParams) (*models.HotWallet, error) {
	items, err := s.store.Wallets().Hot(repos.WithTx(tx)).FindEVMByExternalID(ctx,
		params.ExternalWalletID,
		wconstants.EVMBlockchains().Strings(),
		params.OwnerID,
	)
	if err != nil {
		return nil, fmt.Errorf("find evm address by external id: %w", err)
	}
	if len(items) == 0 {
		return nil, nil //nolint:nilnil // no wallet is not an error
	}
	return items[0], nil
}

// findActive returns the active wallet of the external id in the blockchain, nil if none.
func (s *HotWallets) findActive(ctx context.Context, tx pgx.Tx, params CreateHotWalletParams) (*models.HotWallet, error) {
	isDirty := false
	found, err := s.store.Wallets().Hot(repos.WithTx(tx)).Find(ctx, FindHotWalletsParams{
		OwnerID:          &params.OwnerID,
		Blockchain:       &params.Blockchain,
		ExternalWalletID: &params.ExternalWalletID,
		IsDirty:          &isDirty,
	})
	if err != nil {
		return nil, fmt.Errorf("find hot wallets: %w", err)
	}
	for _, wallet := range found.Items {
		if wallet.IsActive {
			return wallet, nil
		}
	}
	return nil, nil //nolint:nilnil // no wallet is not an error
}

// deriveAddress derives the address from the owner's account key: no seed in processing.
func (s *HotWallets) deriveAddress(blockchain wconstants.BlockchainType, key walletsdk.AccountKey, sequence int32) (string, error) {
	address, err := s.keys.sdk.AddressFromAccount(blockchain, key, uint32(sequence)) //nolint:gosec
	if err != nil {
		return "", fmt.Errorf("generate adresses: %w", err)
	}
	return address, nil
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
