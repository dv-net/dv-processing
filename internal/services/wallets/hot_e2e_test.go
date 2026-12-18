package wallets_test

import (
	"context"
	"crypto/ed25519"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/dv-net/dv-signer/pkg/attest"
	"github.com/dv-net/go-bip39"
	"github.com/dv-net/mx/logger"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/dv-net/dv-processing/internal/config"
	"github.com/dv-net/dv-processing/internal/dispatcher"
	"github.com/dv-net/dv-processing/internal/models"
	"github.com/dv-net/dv-processing/internal/services/wallets"
	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/signer/reference"
	"github.com/dv-net/dv-processing/internal/signer/signerpb"
	"github.com/dv-net/dv-processing/internal/store"
	"github.com/dv-net/dv-processing/pkg/postgres"
	"github.com/dv-net/dv-processing/pkg/walletsdk"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

const (
	eth      = wconstants.BlockchainTypeEthereum
	bsc      = wconstants.BlockchainTypeBinanceSmartChain
	polygon  = wconstants.BlockchainTypePolygon
	arbitrum = wconstants.BlockchainTypeArbitrum
)

// signedKeys is the reference signer whose account keys are signed as dv-signer does.
type signedKeys struct {
	*reference.Signer
	priv ed25519.PrivateKey
}

func (s signedKeys) AccountKeys(ctx context.Context, ownerID uuid.UUID) ([]signer.AccountKey, error) {
	keys, err := s.Signer.AccountKeys(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	for i := range keys {
		k := &keys[i]
		k.KeyID = "key-" + ownerID.String()
		chain, err := signerpb.Chain(k.Chain)
		if err != nil {
			return nil, err
		}
		addressType, err := signerpb.AddressType(k.Chain, k.AddressType)
		if err != nil {
			return nil, err
		}
		content := attest.AccountPublicKey{KeyID: k.KeyID, Chain: uint32(chain), AddressType: uint32(addressType), Path: k.Path} //nolint:gosec // enums
		copy(content.PublicKey[:], k.PublicKey)
		copy(content.ChainCode[:], k.ChainCode)
		msg, err := content.Message()
		if err != nil {
			return nil, err
		}
		k.Signature = ed25519.Sign(s.priv, msg)
	}
	return keys, nil
}

type hotEnv struct {
	svc   *wallets.Service
	db    *pgxpool.Pool
	owner uuid.UUID
	ctx   context.Context //nolint:containedctx // test helper
}

// newHotEnv creates a new owner in a migrated database (DV_PG_E2E_ADDR, _USER, _PASSWORD, _DB).
func newHotEnv(t *testing.T) hotEnv {
	t.Helper()
	addr := os.Getenv("DV_PG_E2E_ADDR")
	if addr == "" {
		t.Skip("DV_PG_E2E_ADDR is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	l := logger.NewExtended()

	psql, err := postgres.New(ctx, postgres.Config{
		Addr: addr, User: os.Getenv("DV_PG_E2E_USER"), Password: os.Getenv("DV_PG_E2E_PASSWORD"), DBName: os.Getenv("DV_PG_E2E_DB"),
		PingInterval: 10, MinConns: 1, MaxConns: 20,
	}, l)
	require.NoError(t, err)
	t.Cleanup(psql.DB.Close)
	st := store.New(psql)

	entropy, err := bip39.NewEntropy(128)
	require.NoError(t, err)
	mnemonic, err := bip39.NewMnemonic(entropy)
	require.NoError(t, err)
	clientID, ownerID := uuid.New(), uuid.New()
	_, err = psql.DB.Exec(ctx, `insert into clients (id, secret_key, callback_url) values ($1, 'x', 'http://x')`, clientID)
	require.NoError(t, err)
	_, err = psql.DB.Exec(ctx, `insert into owners (id, external_id, client_id, mnemonic) values ($1, $2, $3, $4)`,
		ownerID, ownerID.String(), clientID, mnemonic)
	require.NoError(t, err)

	pub, priv, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	sdk := walletsdk.New(walletsdk.Config{})
	sgn := signedKeys{
		Signer: reference.New(ownersOf{ownerID: {ID: ownerID, Mnemonic: mnemonic}}, false, sdk),
		priv:   priv,
	}
	broker := dispatcher.New()
	go broker.CreatedHotWalletDispatcher().Start()

	return hotEnv{
		svc:   wallets.New(l, &config.Config{}, st, broker, sdk, sgn, wallets.NewSignerKeys(st), pub),
		db:    psql.DB,
		owner: ownerID,
		ctx:   ctx,
	}
}

func (e hotEnv) create(b wconstants.BlockchainType, externalID string) (*models.HotWallet, error) {
	return e.svc.Hot().Create(e.ctx, wallets.CreateHotWalletParams{OwnerID: e.owner, Blockchain: b, ExternalWalletID: externalID})
}

func (e hotEnv) setCounter(t *testing.T, b wconstants.BlockchainType, next int) {
	t.Helper()
	_, err := e.db.Exec(e.ctx, `insert into owner_sequences (owner_id, blockchain, next_sequence) values ($1, $2, $3)
		on conflict (owner_id, blockchain) do update set next_sequence = excluded.next_sequence`, e.owner, b.String(), next)
	require.NoError(t, err)
}

// moveWallet makes the wallet belong to another external wallet.
func (e hotEnv) moveWallet(t *testing.T, b wconstants.BlockchainType, from, to string) {
	t.Helper()
	res, err := e.db.Exec(e.ctx, `update hot_wallets set external_wallet_id = $1
		where owner_id = $2 and blockchain = $3 and external_wallet_id = $4`, to, e.owner, b.String(), from)
	require.NoError(t, err)
	require.EqualValues(t, 1, res.RowsAffected())
}

// TestHotEVMSharedSequenceTaken: two external wallets got one sequence in different EVM
// blockchains, so neither could be created in the blockchains of the other.
func TestHotEVMSharedSequenceTaken(t *testing.T) {
	e := newHotEnv(t)
	first, second := uuid.NewString(), uuid.NewString()
	for _, b := range wconstants.EVMBlockchains() {
		e.setCounter(t, b, 4384)
	}

	var old string
	for _, b := range []wconstants.BlockchainType{eth, bsc, polygon, arbitrum} {
		w, err := e.create(b, first)
		require.NoError(t, err)
		require.EqualValues(t, 4384, w.Sequence)
		old = w.Address
	}
	e.moveWallet(t, arbitrum, first, second)

	w, err := e.create(bsc, second)
	require.NoError(t, err)
	require.NotEqual(t, old, w.Address)
	require.EqualValues(t, 4385, w.Sequence)

	again, err := e.create(bsc, second)
	require.NoError(t, err)
	require.Equal(t, w.ID, again.ID, "a repeated request returns the same wallet")

	// the other blockchains follow the new sequence
	w2, err := e.create(eth, second)
	require.NoError(t, err)
	require.Equal(t, w.Address, w2.Address)

	w3, err := e.create(arbitrum, first)
	require.NoError(t, err)
	require.NotEqual(t, old, w3.Address, "arbitrum address of the second wallet is not given to the first one")
}

// TestHotEVMCountersDiffer: a new sequence is free in every EVM blockchain.
func TestHotEVMCountersDiffer(t *testing.T) {
	e := newHotEnv(t)
	for range 3 {
		_, err := e.create(bsc, uuid.NewString())
		require.NoError(t, err)
	}

	external := uuid.NewString()
	var address string
	for _, b := range wconstants.EVMBlockchains() {
		w, err := e.create(b, external)
		require.NoError(t, err)
		if address == "" {
			address = w.Address
		}
		require.Equal(t, address, w.Address)
	}
}

// TestHotEVMConcurrent creates many external wallets in all EVM blockchains at once, as
// dv-merchant does, with and without processing wallets created at the same time.
func TestHotEVMConcurrent(t *testing.T) {
	for _, withProcessing := range []bool{false, true} {
		name := "hot"
		if withProcessing {
			name = "hot and processing"
		}
		t.Run(name, func(t *testing.T) {
			e := newHotEnv(t)
			const externals = 25
			evm := wconstants.EVMBlockchains()

			var (
				wg   sync.WaitGroup
				mu   sync.Mutex
				errs []error
			)
			start := make(chan struct{})
			run := func(fn func() error) {
				wg.Go(func() {
					<-start
					if err := fn(); err != nil {
						mu.Lock()
						errs = append(errs, err)
						mu.Unlock()
					}
				})
			}
			// the keys are stored by the first request
			_, err := e.create(eth, uuid.NewString())
			require.NoError(t, err)

			for i := range externals {
				external := uuid.NewString()
				for j := range evm {
					b := evm[(i+j)%len(evm)]
					for range 2 {
						run(func() error { _, err := e.create(b, external); return err })
					}
				}
			}
			if withProcessing {
				for _, b := range evm {
					run(func() error {
						_, err := e.svc.Processing().Create(e.ctx, wallets.CreateProcessingWalletParams{OwnerID: e.owner, Blockchain: b})
						return err
					})
				}
			}
			close(start)
			wg.Wait()
			require.NoError(t, errors.Join(errs...))

			var total, shared, split int
			require.NoError(t, e.db.QueryRow(e.ctx, `select count(*) from hot_wallets where owner_id = $1`, e.owner).Scan(&total))
			require.Equal(t, externals*len(evm)+1, total, "one wallet per external wallet and blockchain")

			require.NoError(t, e.db.QueryRow(e.ctx, `select count(*) from (
				select 1 from (
					select blockchain, address from hot_wallets where owner_id = $1
					union all
					select blockchain, address from processing_wallets where owner_id = $1
				) w group by blockchain, address having count(*) > 1) d`, e.owner).Scan(&shared))
			require.Zero(t, shared, "an address belongs to one wallet in a blockchain")

			if !withProcessing {
				require.NoError(t, e.db.QueryRow(e.ctx, `select count(*) from (
					select 1 from hot_wallets where owner_id = $1
					group by external_wallet_id having count(distinct address) > 1) d`, e.owner).Scan(&split))
				require.Zero(t, split, "an external wallet has one address in all EVM blockchains")
			}
		})
	}
}
