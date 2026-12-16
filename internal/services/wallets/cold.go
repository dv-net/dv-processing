package wallets

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/dv-net/dv-processing/internal/models"
	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/store"
	"github.com/dv-net/dv-processing/internal/store/repos"
	"github.com/dv-net/dv-processing/internal/store/repos/repo_wallets"
	"github.com/dv-net/dv-processing/internal/store/repos/repo_wallets_cold"
	"github.com/dv-net/dv-processing/internal/store/storecmn"
	"github.com/dv-net/dv-processing/pkg/walletsdk"
	"github.com/dv-net/dv-processing/pkg/walletsdk/bch"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	"github.com/go-playground/validator/v10"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

type ColdWallets struct {
	store     store.IStore
	validator *validator.Validate
	sdk       *walletsdk.SDK
	signer    signer.Signer
}

func newColdWallets(
	store store.IStore,
	validator *validator.Validate,
	sdk *walletsdk.SDK,
	sgn signer.Signer,
) *ColdWallets {
	return &ColdWallets{
		validator: validator,
		store:     store,
		sdk:       sdk,
		signer:    sgn,
	}
}

type CreateColdWalletParams struct {
	Blockchain wconstants.BlockchainType
	Address    string
	OwnerID    uuid.UUID
}

// Create creates a cold wallet
func (s *ColdWallets) Create(ctx context.Context, params CreateColdWalletParams, opts ...repos.Option) (*models.ColdWallet, error) {
	createParams := repo_wallets_cold.CreateParams{
		Blockchain: params.Blockchain,
		OwnerID:    params.OwnerID,
		Address:    params.Address,
		IsActive:   true,
	}

	// validate create params
	if err := s.validator.Struct(createParams); err != nil {
		return nil, fmt.Errorf("validation error: %w", err)
	}

	if params.Blockchain == wconstants.BlockchainTypeBitcoinCash {
		ok, err := bch.IsLegacyAddress(params.Address, s.sdk.BCH.ChainParams())
		if err != nil {
			return nil, err
		}

		if ok {
			return nil, fmt.Errorf("legacy address is not allowed")
		}
	}

	newItem, err := s.store.Wallets().Cold(opts...).Create(ctx, createParams)
	if err != nil {
		return nil, err
	}

	s.store.Cache().ColdWallets().Store(cacherKey(params.Blockchain, params.Address), newItem)

	return newItem, nil
}

// ColdWalletsOfBlockchain is the full new list of cold wallets of one blockchain.
type ColdWalletsOfBlockchain struct {
	Blockchain wconstants.BlockchainType
	Addresses  []string
}

// ErrColdChainFamilies: one request may not change cold wallets of several dv-signer
// chain families, because dv-signer accepts a TOTP code only once.
var ErrColdChainFamilies = errors.New("cold wallets of several chain families can not be changed with one code: send each family (EVM, Tron, Bitcoin, ...) in a separate request")

// ErrColdDuplicateBlockchain: a blockchain is given twice in one request.
var ErrColdDuplicateBlockchain = errors.New("blockchain is given more than once")

// BatchAttachColdWallets replaces the cold wallets of the owner in the blockchains of
// items in one db transaction.
//
// All blockchains must belong to one dv-signer chain (all EVM blockchains share one):
// dv-signer checks the code once and attests the new list of the chain (for EVM - the
// cold wallets of all EVM blockchains of the owner) in the same db transaction, and the
// signed list is stored for signing.
func (s *ColdWallets) BatchAttachColdWallets(ctx context.Context, ownerID uuid.UUID, items []ColdWalletsOfBlockchain, code string) error {
	if ownerID == uuid.Nil {
		return storecmn.ErrEmptyID
	}
	if err := ValidateColdItems(items); err != nil {
		return err
	}

	sf, err := s.signer.SecondFactor(ctx, ownerID)
	if err != nil {
		return fmt.Errorf("signer of owner: %w", err)
	}

	return pgx.BeginTxFunc(ctx, s.store.PSQLConn(), pgx.TxOptions{}, func(tx pgx.Tx) error {
		for _, item := range items {
			if err := s.DeleteAllByBlockchainAndOwnerID(ctx, DeleteAllColdWalletsParams{
				OwnerID:    &ownerID,
				Blockchain: &item.Blockchain,
			}, repos.WithTx(tx)); err != nil {
				return fmt.Errorf("delete cold wallets of %s: %w", item.Blockchain, err)
			}

			for _, address := range item.Addresses {
				if _, err := s.Create(ctx, CreateColdWalletParams{
					Blockchain: item.Blockchain,
					Address:    address,
					OwnerID:    ownerID,
				}, repos.WithTx(tx)); err != nil {
					return fmt.Errorf("create cold wallet %s of %s: %w", address, item.Blockchain, err)
				}
			}
		}

		return s.attest(ctx, tx, sf, ownerID, items[0].Blockchain, code)
	})
}

// ValidateColdItems checks that items are not empty, have valid blockchains without
// repeats and belong to one dv-signer chain.
func ValidateColdItems(items []ColdWalletsOfBlockchain) error {
	if len(items) == 0 {
		return errors.New("no blockchains to update")
	}
	seen := make(map[wconstants.BlockchainType]struct{}, len(items))
	chain := signer.ColdListChain(items[0].Blockchain)
	for _, item := range items {
		if !item.Blockchain.Valid() {
			return fmt.Errorf("invalid blockchain: %s", item.Blockchain)
		}
		if _, ok := seen[item.Blockchain]; ok {
			return fmt.Errorf("%w: %s", ErrColdDuplicateBlockchain, item.Blockchain)
		}
		seen[item.Blockchain] = struct{}{}
		if signer.ColdListChain(item.Blockchain) != chain {
			return fmt.Errorf("%w (%s and %s)", ErrColdChainFamilies, items[0].Blockchain, item.Blockchain)
		}
	}
	return nil
}

// attest attests the owner's cold wallets of the dv-signer chain of the blockchain and
// stores the signed list. If the commit fails afterwards, dv-signer has a newer version
// than processing: the stale list is refused until the cold wallets are saved again.
func (s *ColdWallets) attest(ctx context.Context, tx pgx.Tx, sf signer.SecondFactor, ownerID uuid.UUID, blockchain wconstants.BlockchainType, code string) error {
	chain := signer.ColdListChain(blockchain)

	all, err := s.store.Wallets().Cold(repos.WithTx(tx)).GetAllByOwnerID(ctx, ownerID)
	if err != nil {
		return fmt.Errorf("get cold wallets: %w", err)
	}
	addresses := make([]string, 0, len(all))
	for _, w := range all {
		if signer.ColdListChain(w.Blockchain) == chain {
			addresses = append(addresses, w.Address)
		}
	}

	list, err := sf.AttestColdWallets(ctx, blockchain, addresses, code)
	if err != nil {
		return fmt.Errorf("attest cold wallets in dv-signer: %w", err)
	}

	if list.Version > math.MaxInt64 {
		return fmt.Errorf("cold list version %d is out of range", list.Version)
	}
	if err := s.store.Wallets().Common(repos.WithTx(tx)).SaveColdList(ctx, repo_wallets.SaveColdListParams{
		OwnerID:    ownerID,
		Chain:      chain,
		Version:    int64(list.Version),
		ActiveFrom: pgtype.Timestamptz{Time: list.ActiveFrom, Valid: true},
		Addresses:  list.Addresses,
		List:       list.Raw,
	}); err != nil {
		return fmt.Errorf("save cold list: %w", err)
	}

	return nil
}

// List returns the owner's cold wallet list attested by dv-signer for the blockchain, nil
// when there is none.
func (s *ColdWallets) List(ctx context.Context, ownerID uuid.UUID, blockchain wconstants.BlockchainType) (*signer.ColdList, error) {
	row, err := s.store.Wallets().Common().GetColdList(ctx, repo_wallets.GetColdListParams{
		OwnerID: ownerID,
		Chain:   signer.ColdListChain(blockchain),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil //nolint:nilnil // no list
	}
	if err != nil {
		return nil, fmt.Errorf("get cold list: %w", err)
	}
	if row.Version <= 0 {
		return nil, fmt.Errorf("cold list of owner %s has version %d", ownerID, row.Version)
	}

	return &signer.ColdList{
		Chain:      row.Chain,
		Version:    uint64(row.Version),
		ActiveFrom: row.ActiveFrom.Time,
		Addresses:  row.Addresses,
		Raw:        row.List,
	}, nil
}

// GetAllByOwnerID returns all hot wallets for the owner.
func (s *ColdWallets) GetAllByOwnerID(ctx context.Context, ownerID uuid.UUID) ([]*models.ColdWallet, error) {
	return s.store.Wallets().Cold().GetAllByOwnerID(ctx, ownerID)
}

// Get returns a cold wallet by ownerID, address and blockchain.
func (s *ColdWallets) Get(ctx context.Context, ownerID uuid.UUID, blockchain wconstants.BlockchainType, address string) (*models.ColdWallet, error) {
	if ownerID == uuid.Nil {
		return nil, storecmn.ErrEmptyID
	}

	if !blockchain.Valid() {
		return nil, fmt.Errorf("invalid blockchain: %s", blockchain)
	}

	if address == "" {
		return nil, storecmn.ErrEmptyAddress
	}

	data, err := s.store.Wallets().Cold().Get(ctx, repo_wallets_cold.GetParams{
		OwnerID:    ownerID,
		Blockchain: blockchain,
		Address:    address,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, storecmn.ErrNotFound
		}
		return nil, err
	}

	return data, nil
}

type FindColdWalletsParams = repo_wallets_cold.FindParams

// Find returns cold wallets filtered by params.
func (s *ColdWallets) Find(ctx context.Context, params FindColdWalletsParams) (*storecmn.FindResponse[*models.ColdWallet], error) {
	return s.store.Wallets().Cold().Find(ctx, params)
}

type DeleteAllColdWalletsParams = repo_wallets_cold.DeleteAllByOwnerIDParams

// DeleteAllByBlockchainAndOwnerID deletes cold wallets by params.
func (s *ColdWallets) DeleteAllByBlockchainAndOwnerID(ctx context.Context, params DeleteAllColdWalletsParams, opts ...repos.Option) error {
	// TODO: remove pointwise
	s.store.Cache().ColdWallets().Clear()
	return s.store.Wallets().Cold(opts...).Delete(ctx, params)
}

// GetByBlockchainAndAddress returns a cold wallet by blockchain and address.
func (s *ColdWallets) GetByBlockchainAndAddress(ctx context.Context, blockchain wconstants.BlockchainType, address string) (*models.ColdWallet, error) {
	if !blockchain.Valid() {
		return nil, fmt.Errorf("invalid blockchain: %s", blockchain)
	}

	if address == "" {
		return nil, storecmn.ErrEmptyAddress
	}

	data, err := s.store.Wallets().Cold().GetByBlockchainAndAddress(ctx, blockchain, address)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, storecmn.ErrNotFound
		}
		return nil, err
	}

	return data, nil
}
