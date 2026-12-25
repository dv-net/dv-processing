package owners_test

import (
	"context"
	"crypto/ed25519"
	"os"
	"testing"
	"time"

	"github.com/dv-net/dv-signer/pkg/attest"
	"github.com/dv-net/dv-signer/pkg/importseal"
	"github.com/dv-net/go-bip39"
	"github.com/dv-net/mx/logger"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	signerv1 "github.com/dv-net/dv-signer/api/signer/v1"

	"github.com/dv-net/dv-processing/internal/config"
	"github.com/dv-net/dv-processing/internal/dispatcher"
	"github.com/dv-net/dv-processing/internal/services/owners"
	"github.com/dv-net/dv-processing/internal/services/wallets"
	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/signer/remote"
	"github.com/dv-net/dv-processing/internal/store"
	"github.com/dv-net/dv-processing/pkg/postgres"
	"github.com/dv-net/dv-processing/pkg/walletsdk"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

const ton = wconstants.BlockchainTypeTON

// TestE2ECreateOwner creates owners as dv-merchant does (PrepareCreate, the mnemonic sealed
// by the client, Create) against a migrated empty database (DV_PG_E2E_*) and a real
// dv-signer (DV_SIGNER_E2E_* of internal/signer/remote, vault unlocked).
func TestE2ECreateOwner(t *testing.T) {
	addr := os.Getenv("DV_PG_E2E_ADDR")
	if addr == "" || os.Getenv("DV_SIGNER_E2E_ADDR") == "" {
		t.Skip("DV_PG_E2E_ADDR or DV_SIGNER_E2E_ADDR is not set")
	}
	ctx := context.Background()
	l := logger.NewExtended()

	psql, err := postgres.New(ctx, postgres.Config{
		Addr: addr, User: os.Getenv("DV_PG_E2E_USER"), Password: os.Getenv("DV_PG_E2E_PASSWORD"), DBName: os.Getenv("DV_PG_E2E_DB"),
		PingInterval: 10, MinConns: 1, MaxConns: 8,
	}, l)
	require.NoError(t, err)
	st := store.New(psql)
	db := st.PSQLConn()

	conf := config.Signer{
		Addr:     os.Getenv("DV_SIGNER_E2E_ADDR"),
		CertFile: os.Getenv("DV_SIGNER_E2E_CERT"), KeyFile: os.Getenv("DV_SIGNER_E2E_KEY"),
		ServerPin: os.Getenv("DV_SIGNER_E2E_PIN"), IdentityPublicKey: os.Getenv("DV_SIGNER_E2E_IDENTITY"),
		Timeout: 30 * time.Second,
	}
	identity, err := conf.Identity()
	require.NoError(t, err)
	keys := wallets.NewSignerKeys(st)
	rem, err := remote.New(conf, keys, remote.Networks{EVMChainIDs: map[wconstants.BlockchainType]uint64{
		wconstants.BlockchainTypeEthereum:          1,
		wconstants.BlockchainTypeBinanceSmartChain: 56,
	}, TON: true})
	require.NoError(t, err)
	broker := dispatcher.New()
	go broker.CreatedHotWalletDispatcher().Start()
	sdk := walletsdk.New(walletsdk.Config{})
	tonConf := &config.Config{}
	tonConf.Blockchain.TON.Enabled = true
	walletsSvc := wallets.New(l, tonConf, st, broker, sdk, rem, keys, identity)
	svc := owners.New(tonConf, st, walletsSvc, rem)

	clientID, otherClient := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{clientID, otherClient} {
		_, err = db.Exec(ctx, `insert into clients (id, secret_key, callback_url) values ($1, 'x', 'http://x')`, id)
		require.NoError(t, err)
	}

	// what dv-merchant does with PrepareCreate
	seal := func(t *testing.T, p owners.PreparedOwner, pinned ed25519.PublicKey, mnemonic string) *signer.SealedMnemonic {
		t.Helper()
		require.Equal(t, []byte(pinned), p.ImportKey.Identity)
		content := attest.ImportKey{ID: p.ImportKey.ID, ExpiresAt: p.ImportKey.ExpiresAt.Unix()}
		copy(content.PublicKey[:], p.ImportKey.PublicKey)
		msg, err := content.Message()
		require.NoError(t, err)
		require.NoError(t, attest.Verify(pinned, msg, p.ImportKey.Signature))
		payload, err := proto.Marshal(&signerv1.ImportPayload{Mnemonic: []byte(mnemonic)})
		require.NoError(t, err)
		enc, blob, err := importseal.Seal(p.ImportKey.PublicKey, p.ImportKey.ID, p.OwnerID.String(), payload)
		require.NoError(t, err)
		return &signer.SealedMnemonic{ImportKeyID: p.ImportKey.ID, EncapsulatedKey: enc, Blob: blob}
	}
	newMnemonic := func(t *testing.T) string {
		entropy, err := bip39.NewEntropy(256)
		require.NoError(t, err)
		m, err := bip39.NewMnemonic(entropy)
		require.NoError(t, err)
		return m
	}

	external := uuid.NewString()
	prep, err := svc.PrepareCreate(ctx, owners.PrepareCreateParams{ClientID: clientID, ExternalID: external})
	require.NoError(t, err)
	require.True(t, prep.ExpiresAt.After(time.Now()))
	mnemonic := newMnemonic(t)
	sealed := seal(t, prep, identity, mnemonic)

	t.Run("the reservation is bound to the client and the external id", func(t *testing.T) {
		_, err := svc.Create(ctx, owners.CreateParams{ClientID: otherClient, ExternalID: external, OwnerID: prep.OwnerID, Sealed: sealed})
		require.ErrorIs(t, err, owners.ErrNoReservation)
		_, err = svc.Create(ctx, owners.CreateParams{ClientID: clientID, ExternalID: uuid.NewString(), OwnerID: prep.OwnerID, Sealed: sealed})
		require.ErrorIs(t, err, owners.ErrNoReservation)
		_, err = svc.Create(ctx, owners.CreateParams{ClientID: clientID, ExternalID: external, OwnerID: uuid.New(), Sealed: sealed})
		require.ErrorIs(t, err, owners.ErrNoReservation)
	})

	t.Run("a blob sealed for another reservation is refused and the reservation kept", func(t *testing.T) {
		other, err := svc.PrepareCreate(ctx, owners.PrepareCreateParams{ClientID: clientID, ExternalID: external})
		require.NoError(t, err)
		_, err = svc.Create(ctx, owners.CreateParams{ClientID: clientID, ExternalID: external, OwnerID: other.OwnerID, Sealed: sealed})
		require.Error(t, err)
		var n int
		require.NoError(t, db.QueryRow(ctx, `select count(*) from owners where id = $1`, other.OwnerID).Scan(&n))
		require.Zero(t, n)
		require.NoError(t, db.QueryRow(ctx, `select count(*) from owner_reservations where id = $1`, other.OwnerID).Scan(&n))
		require.Equal(t, 1, n, "a failed create keeps the reservation")
	})

	created, err := svc.Create(ctx, owners.CreateParams{ClientID: clientID, ExternalID: external, OwnerID: prep.OwnerID, Sealed: sealed})
	require.NoError(t, err)
	require.Equal(t, prep.OwnerID, created.ID)
	require.Len(t, created.MasterFingerprint, 8)

	t.Run("dv-signer stored the mnemonic, processing did not", func(t *testing.T) {
		local, err := walletsdk.New(walletsdk.Config{}).AccountKeys(mnemonic, "")
		require.NoError(t, err)
		got, err := rem.AccountKeys(ctx, created.ID)
		require.NoError(t, err)
		require.Len(t, got, len(local))
		for i := range local {
			require.Equal(t, local[i], got[i].AccountKey)
		}
		var stored string
		require.NoError(t, db.QueryRow(ctx, `select mnemonic from owners where id = $1`, created.ID).Scan(&stored))
		require.Empty(t, stored)
		require.NoError(t, rem.Ready(ctx, created.ID))

		var wallets int
		require.NoError(t, db.QueryRow(ctx, `select count(*) from processing_wallets where owner_id = $1`, created.ID).Scan(&wallets))
		require.Equal(t, len(wconstants.AllBlockchains), wallets)
	})

	t.Run("TON wallets are derived by dv-signer", func(t *testing.T) {
		processing, err := walletsSvc.Processing().GetByBlockchain(ctx, created.ID, ton)
		require.NoError(t, err)
		want, err := sdk.TON.AddressWallet(mnemonic, "", 0)
		require.NoError(t, err)
		require.Equal(t, want, processing.Address)

		for range 2 {
			params := wallets.CreateHotWalletParams{OwnerID: created.ID, Blockchain: ton, ExternalWalletID: uuid.NewString()}
			hot, err := walletsSvc.Hot().Create(ctx, params)
			require.NoError(t, err)
			require.Positive(t, hot.Sequence, "0 is the processing wallet")
			want, err := sdk.TON.AddressWallet(mnemonic, "", uint32(hot.Sequence))
			require.NoError(t, err)
			require.Equal(t, want, hot.Address)

			again, err := walletsSvc.Hot().Create(ctx, params)
			require.NoError(t, err)
			require.Equal(t, hot.Address, again.Address, "the same external wallet")
		}
	})

	t.Run("the reservation is taken once", func(t *testing.T) {
		_, err := svc.Create(ctx, owners.CreateParams{ClientID: clientID, ExternalID: external, OwnerID: prep.OwnerID, Sealed: sealed})
		require.Error(t, err)
		_, err = svc.PrepareCreate(ctx, owners.PrepareCreateParams{ClientID: clientID, ExternalID: external})
		require.ErrorIs(t, err, owners.ErrExternalIDExists)
	})

	t.Run("an expired reservation is refused", func(t *testing.T) {
		ext := uuid.NewString()
		p, err := svc.PrepareCreate(ctx, owners.PrepareCreateParams{ClientID: clientID, ExternalID: ext})
		require.NoError(t, err)
		_, err = db.Exec(ctx, `update owner_reservations set expires_at = now() - interval '1 second' where id = $1`, p.OwnerID)
		require.NoError(t, err)
		_, err = svc.Create(ctx, owners.CreateParams{ClientID: clientID, ExternalID: ext, OwnerID: p.OwnerID, Sealed: seal(t, p, identity, newMnemonic(t))})
		require.ErrorIs(t, err, owners.ErrNoReservation)
	})

	t.Run("the deprecated plain mnemonic is sealed by processing and not stored", func(t *testing.T) {
		m := newMnemonic(t)
		o, err := svc.Create(ctx, owners.CreateParams{ClientID: clientID, ExternalID: uuid.NewString(), Mnemonic: m})
		require.NoError(t, err)
		require.NotEmpty(t, o.MasterFingerprint)
		var stored string
		require.NoError(t, db.QueryRow(ctx, `select mnemonic from owners where id = $1`, o.ID).Scan(&stored))
		require.Empty(t, stored)
	})
}
