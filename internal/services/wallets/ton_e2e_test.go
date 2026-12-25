package wallets_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/dv-net/go-bip39"
	"github.com/dv-net/mx/logger"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/dv-net/dv-processing/internal/config"
	"github.com/dv-net/dv-processing/internal/dispatcher"
	"github.com/dv-net/dv-processing/internal/services/owners"
	"github.com/dv-net/dv-processing/internal/services/wallets"
	"github.com/dv-net/dv-processing/internal/signer/remote"
	"github.com/dv-net/dv-processing/internal/store"
	"github.com/dv-net/dv-processing/internal/store/storecmn"
	"github.com/dv-net/dv-processing/pkg/postgres"
	"github.com/dv-net/dv-processing/pkg/walletsdk"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

// TestE2ETONEnabledLater creates an owner while TON is disabled and enables it afterwards: the
// start of processing creates the missing wallet and binds it in dv-signer. The environment is
// that of TestE2EAutoMigration, dv-signer has "ton" in networks.enabled.
func TestE2ETONEnabledLater(t *testing.T) {
	const ton = wconstants.BlockchainTypeTON
	addr := os.Getenv("DV_PG_E2E_ADDR")
	if addr == "" || os.Getenv("DV_SIGNER_E2E_ADDR") == "" {
		t.Skip("DV_PG_E2E_ADDR or DV_SIGNER_E2E_ADDR is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	l := logger.NewExtended()

	psql, err := postgres.New(ctx, postgres.Config{
		Addr: addr, User: os.Getenv("DV_PG_E2E_USER"), Password: os.Getenv("DV_PG_E2E_PASSWORD"), DBName: os.Getenv("DV_PG_E2E_DB"),
		PingInterval: 10, MinConns: 1, MaxConns: 8,
	}, l)
	require.NoError(t, err)
	st := store.New(psql)
	conf := config.Signer{
		Addr:     os.Getenv("DV_SIGNER_E2E_ADDR"),
		CertFile: os.Getenv("DV_SIGNER_E2E_CERT"), KeyFile: os.Getenv("DV_SIGNER_E2E_KEY"),
		ServerPin: os.Getenv("DV_SIGNER_E2E_PIN"), IdentityPublicKey: os.Getenv("DV_SIGNER_E2E_IDENTITY"),
		Timeout: 30 * time.Second,
	}
	identity, err := conf.Identity()
	require.NoError(t, err)
	keys := wallets.NewSignerKeys(st)
	sdk := walletsdk.New(walletsdk.Config{})
	broker := dispatcher.New()
	go broker.CreatedHotWalletDispatcher().Start()

	service := func(enabled bool) (*config.Config, *remote.Signer, *wallets.Service) {
		c := &config.Config{}
		c.Blockchain.TON.Enabled = enabled
		rem, err := remote.New(conf, keys, remote.Networks{TON: enabled})
		require.NoError(t, err)
		return c, rem, wallets.New(l, c, st, broker, sdk, rem, keys, identity)
	}

	clientID := uuid.New()
	_, err = st.PSQLConn().Exec(ctx, `insert into clients (id, secret_key, callback_url) values ($1, 'x', 'http://x')`, clientID)
	require.NoError(t, err)
	entropy, err := bip39.NewEntropy(128)
	require.NoError(t, err)
	mnemonic, err := bip39.NewMnemonic(entropy)
	require.NoError(t, err)

	offConf, offRem, off := service(false)
	owner, err := owners.New(offConf, st, off, offRem).Create(ctx, owners.CreateParams{ClientID: clientID, ExternalID: uuid.NewString(), Mnemonic: mnemonic})
	require.NoError(t, err)
	_, err = off.Processing().GetByBlockchain(ctx, owner.ID, ton)
	require.ErrorIs(t, err, storecmn.ErrNotFound)
	_, err = off.Hot().Create(ctx, wallets.CreateHotWalletParams{OwnerID: owner.ID, Blockchain: ton, ExternalWalletID: "x"})
	require.ErrorContains(t, err, "not enabled")

	_, rem, on := service(true)
	go func() { _ = on.Start(ctx) }()
	want, err := sdk.TON.AddressWallet(mnemonic, "", 0)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		w, err := on.Processing().GetByBlockchain(ctx, owner.ID, ton)
		return err == nil && w.Address == want
	}, 20*time.Second, 100*time.Millisecond)

	n, err := rem.SyncProcessingWallets(ctx, owner.ID, map[wconstants.BlockchainType]uint32{ton: 0})
	require.NoError(t, err)
	require.Zero(t, n, "bound when created")
}
