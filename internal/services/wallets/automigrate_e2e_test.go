package wallets_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // RFC 6238
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/dv-net/go-bip39"
	"github.com/dv-net/mx/logger"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/dv-net/dv-processing/internal/config"
	"github.com/dv-net/dv-processing/internal/models"
	"github.com/dv-net/dv-processing/internal/services/wallets"
	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/signer/reference"
	"github.com/dv-net/dv-processing/internal/signer/remote"
	"github.com/dv-net/dv-processing/internal/store"
	"github.com/dv-net/dv-processing/pkg/encryption"
	"github.com/dv-net/dv-processing/pkg/postgres"
	"github.com/dv-net/dv-processing/pkg/walletsdk"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

// TestE2EAutoMigration runs the automatic migration of owners created before dv-signer
// against a migrated empty database (DV_PG_E2E_ADDR, _USER, _PASSWORD, _DB) and a real
// dv-signer (the DV_SIGNER_E2E_* variables of internal/signer/remote, vault unlocked).
func TestE2EAutoMigration(t *testing.T) {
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
	}})
	require.NoError(t, err)
	sdk := walletsdk.New(walletsdk.Config{})
	svc := wallets.New(l, &config.Config{}, st, nil, sdk, rem, keys, identity)

	clientID := uuid.New()
	_, err = db.Exec(ctx, `insert into clients (id, secret_key, callback_url) values ($1, 'x', 'http://x')`, clientID)
	require.NoError(t, err)

	// legacyOwner stores an owner as processing did before dv-signer: encrypted mnemonic,
	// encrypted otp_data, wallets issued from the mnemonic.
	legacyOwner := func(t *testing.T, tamper bool) uuid.UUID {
		t.Helper()
		entropy, err := bip39.NewEntropy(128)
		require.NoError(t, err)
		mnemonic, err := bip39.NewMnemonic(entropy)
		require.NoError(t, err)
		id := uuid.New()

		local, err := reference.New(ownersOf{id: {ID: id, Mnemonic: mnemonic, PassPhrase: pgtype.Text{String: "pp", Valid: true}}}, false, sdk).AccountKeys(ctx, id)
		require.NoError(t, err)
		address := func(b wconstants.BlockchainType, seq uint32) string {
			chain, err := walletsdk.AccountChainOf(b)
			require.NoError(t, err)
			for _, k := range local {
				if k.Chain == chain {
					a, err := sdk.AddressFromAccount(b, k.AccountKey, seq)
					require.NoError(t, err)
					return a
				}
			}
			t.Fatalf("no key of %s", b)
			return ""
		}

		secret := []byte(id.String()[:10])
		encMnemonic, err := encryption.Encrypt(mnemonic, id.String())
		require.NoError(t, err)
		otp := fmt.Sprintf(`{"otp_secret":%q,"otp_confirmed":true}`, base32.StdEncoding.EncodeToString(secret))
		encOTP, err := encryption.Encrypt(otp, id.String())
		require.NoError(t, err)
		_, err = db.Exec(ctx, `insert into owners (id, external_id, client_id, mnemonic, pass_phrase, otp_data) values ($1, $2, $3, $4, 'pp', $5)`,
			id, id.String(), clientID, encMnemonic, encOTP)
		require.NoError(t, err)

		for _, b := range []wconstants.BlockchainType{wconstants.BlockchainTypeBitcoin, wconstants.BlockchainTypeTron,
			wconstants.BlockchainTypeEthereum, wconstants.BlockchainTypeBinanceSmartChain} {
			_, err = db.Exec(ctx, `insert into processing_wallets (blockchain, address, owner_id, sequence) values ($1, $2, $3, 0)`, b, address(b, 0), id)
			require.NoError(t, err)
		}
		hotBTC := address(wconstants.BlockchainTypeBitcoin, 3)
		if tamper {
			hotBTC = address(wconstants.BlockchainTypeBitcoin, 4)
		}
		for _, h := range []struct {
			b   wconstants.BlockchainType
			a   string
			seq int
		}{{wconstants.BlockchainTypeBitcoin, hotBTC, 3}, {wconstants.BlockchainTypeEthereum, address(wconstants.BlockchainTypeEthereum, 2), 2}} {
			_, err = db.Exec(ctx, `insert into hot_wallets (blockchain, address, owner_id, external_wallet_id, sequence) values ($1, $2, $3, $4, $5)`,
				h.b, h.a, id, uuid.NewString(), h.seq)
			require.NoError(t, err)
		}
		_, err = db.Exec(ctx, `insert into cold_wallets (blockchain, address, owner_id, is_active) values
			('ethereum', '0x1111111111111111111111111111111111111111', $1, true),
			('tron', $2, $1, false)`, id, address(wconstants.BlockchainTypeTron, 900))
		require.NoError(t, err)
		return id
	}

	good := legacyOwner(t, false)
	bad := legacyOwner(t, true)

	rep, err := svc.MigrateOwners(ctx, rem)
	require.NoError(t, err)
	require.Equal(t, wallets.MigrationReport{Migrated: 1, Failed: 1}, rep)

	t.Run("the owner is linked and signed for", func(t *testing.T) {
		keyID, err := keys.KeyID(ctx, good)
		require.NoError(t, err)
		require.NoError(t, rem.Ready(ctx, good))

		var unsigned int
		require.NoError(t, db.QueryRow(ctx, `select count(*) from owner_account_keys where owner_id = $1 and (key_id is distinct from $2 or signature is null)`, good, keyID).Scan(&unsigned))
		require.Zero(t, unsigned)

		// the cold list holds the active cold wallets only: no tron list
		var chains []string
		require.NoError(t, db.QueryRow(ctx, `select coalesce(array_agg(chain order by chain), '{}') from owner_cold_lists where owner_id = $1`, good).Scan(&chains))
		require.Equal(t, []string{signer.ColdListChain(wconstants.BlockchainTypeEthereum)}, chains)
		list, err := svc.ColdList(ctx, good, wconstants.BlockchainTypeBinanceSmartChain)
		require.NoError(t, err)
		require.True(t, list.Contains(wconstants.BlockchainTypeBinanceSmartChain, "0x1111111111111111111111111111111111111111"))

		sf, err := rem.SecondFactor(ctx, good)
		require.NoError(t, err)
		status, err := sf.Status(ctx)
		require.NoError(t, err)
		require.Equal(t, signer.TOTPConfirmed, status.State)
	})

	t.Run("several EVM blockchains are attested with one code", func(t *testing.T) {
		secret := base32.StdEncoding.EncodeToString([]byte(good.String()[:10]))
		lastStep := time.Now().Unix() / 30
		nextCode := func() string {
			for time.Now().Unix()/30 < lastStep {
				time.Sleep(time.Second)
			}
			c := totpCode(t, secret, lastStep)
			lastStep++
			return c
		}
		version := func() int64 {
			list, err := svc.ColdList(ctx, good, wconstants.BlockchainTypeEthereum)
			require.NoError(t, err)
			return int64(list.Version) //nolint:gosec // test
		}
		cold := func(b wconstants.BlockchainType) []string {
			var a []string
			require.NoError(t, db.QueryRow(ctx, `select coalesce(array_agg(address order by address), '{}') from cold_wallets where owner_id = $1 and blockchain = $2`, good, b).Scan(&a))
			return a
		}
		const (
			eth = "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
			bsc = "0xbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
			arb = "0xcccccccccccccccccccccccccccccccccccccccc"
		)
		v0 := version()

		code := nextCode()
		require.NoError(t, svc.Cold().BatchAttachColdWallets(ctx, good, []wallets.ColdWalletsOfBlockchain{
			{Blockchain: wconstants.BlockchainTypeEthereum, Addresses: []string{eth}},
			{Blockchain: wconstants.BlockchainTypeBinanceSmartChain, Addresses: []string{bsc}},
			{Blockchain: wconstants.BlockchainTypeArbitrum, Addresses: []string{arb}},
		}, code))
		require.Equal(t, v0+1, version(), "one attestation")
		require.Equal(t, []string{eth}, cold(wconstants.BlockchainTypeEthereum), "the old ethereum wallet is replaced")
		list, err := svc.ColdList(ctx, good, wconstants.BlockchainTypeArbitrum)
		require.NoError(t, err)
		require.Equal(t, []string{eth, bsc, arb}, list.Addresses, "the list holds all EVM blockchains")

		t.Run("the same code is refused and nothing changes", func(t *testing.T) {
			err := svc.Cold().BatchAttachColdWallets(ctx, good, []wallets.ColdWalletsOfBlockchain{
				{Blockchain: wconstants.BlockchainTypeEthereum},
			}, code)
			require.ErrorContains(t, err, "already used")
			require.Equal(t, []string{eth}, cold(wconstants.BlockchainTypeEthereum))
			require.Equal(t, v0+1, version())
		})

		const tron = "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t"
		batchSupported := true

		t.Run("one code only removes cold wallets of several chain families", func(t *testing.T) {
			// adding needs a code per family
			require.NoError(t, svc.Cold().BatchAttachColdWallets(ctx, good, []wallets.ColdWalletsOfBlockchain{
				{Blockchain: wconstants.BlockchainTypeTron, Addresses: []string{tron}},
			}, nextCode()))
			require.Equal(t, []string{tron}, cold(wconstants.BlockchainTypeTron))
			require.Equal(t, v0+1, version(), "another family")

			next := nextCode()
			err := svc.Cold().BatchAttachColdWallets(ctx, good, []wallets.ColdWalletsOfBlockchain{
				{Blockchain: wconstants.BlockchainTypeBinanceSmartChain, Addresses: []string{bsc, "0xdddddddddddddddddddddddddddddddddddddddd"}},
				{Blockchain: wconstants.BlockchainTypeTron, Addresses: []string{tron}},
			}, next)
			if errors.Is(err, signer.ErrColdBatchUnsupported) {
				// dv-signer before 0.0.1-RC03: nothing changes and the code stays usable
				batchSupported = false
				require.Equal(t, []string{bsc}, cold(wconstants.BlockchainTypeBinanceSmartChain))
				require.NoError(t, svc.Cold().BatchAttachColdWallets(ctx, good, []wallets.ColdWalletsOfBlockchain{
					{Blockchain: wconstants.BlockchainTypeBinanceSmartChain},
				}, next))
				require.Empty(t, cold(wconstants.BlockchainTypeBinanceSmartChain))
				require.Equal(t, v0+2, version())
				return
			}
			require.ErrorIs(t, err, signer.ErrColdBatchAdds)
			require.Equal(t, []string{bsc}, cold(wconstants.BlockchainTypeBinanceSmartChain), "a refused batch changes nothing")
			require.Equal(t, v0+1, version())

			// removing from both families with the same code: it was not consumed
			require.NoError(t, svc.Cold().BatchAttachColdWallets(ctx, good, []wallets.ColdWalletsOfBlockchain{
				{Blockchain: wconstants.BlockchainTypeBinanceSmartChain},
				{Blockchain: wconstants.BlockchainTypeTron},
			}, next))
			require.Empty(t, cold(wconstants.BlockchainTypeBinanceSmartChain))
			require.Equal(t, []string{eth}, cold(wconstants.BlockchainTypeEthereum), "other blockchains stay")
			require.Empty(t, cold(wconstants.BlockchainTypeTron))
			require.Equal(t, v0+2, version())
			tl, err := svc.ColdList(ctx, good, wconstants.BlockchainTypeTron)
			require.NoError(t, err)
			require.Empty(t, tl.Addresses)

			// the code was consumed once for both families
			err = svc.Cold().BatchAttachColdWallets(ctx, good, []wallets.ColdWalletsOfBlockchain{
				{Blockchain: wconstants.BlockchainTypeTron},
			}, next)
			require.ErrorContains(t, err, "already used")
		})

		t.Run("the last cold wallet of the chain is removed", func(t *testing.T) {
			items := []wallets.ColdWalletsOfBlockchain{
				{Blockchain: wconstants.BlockchainTypeEthereum},
				{Blockchain: wconstants.BlockchainTypeArbitrum},
			}
			if batchSupported {
				items = append(items, wallets.ColdWalletsOfBlockchain{Blockchain: wconstants.BlockchainTypeTron})
			}
			require.NoError(t, svc.Cold().BatchAttachColdWallets(ctx, good, items, nextCode()))
			require.Empty(t, cold(wconstants.BlockchainTypeEthereum))
			require.Equal(t, v0+3, version())
			list, err := svc.ColdList(ctx, good, wconstants.BlockchainTypeEthereum)
			require.NoError(t, err)
			require.Empty(t, list.Addresses)
			if batchSupported {
				require.Empty(t, cold(wconstants.BlockchainTypeTron))
				tl, err := svc.ColdList(ctx, good, wconstants.BlockchainTypeTron)
				require.NoError(t, err)
				require.Empty(t, tl.Addresses)
			}
		})
	})

	t.Run("an owner whose wallet does not derive stays unlinked", func(t *testing.T) {
		_, err := keys.KeyID(ctx, bad)
		require.ErrorIs(t, err, signer.ErrNoKey)
		require.ErrorIs(t, rem.Ready(ctx, bad), signer.ErrNoKey)
	})

	t.Run("the next pass retries only the failed owner", func(t *testing.T) {
		rep, err := svc.MigrateOwners(ctx, rem)
		require.NoError(t, err)
		require.Equal(t, wallets.MigrationReport{Failed: 1}, rep)
	})

	t.Run("instances running at once migrate an owner once", func(t *testing.T) {
		third := legacyOwner(t, false)
		var (
			wg      sync.WaitGroup
			mu      sync.Mutex
			reports []wallets.MigrationReport
		)
		for range 3 {
			wg.Go(func() {
				rep, err := svc.MigrateOwners(ctx, rem)
				require.NoError(t, err)
				mu.Lock()
				reports = append(reports, rep)
				mu.Unlock()
			})
		}
		wg.Wait()
		migrated := 0
		for _, r := range reports {
			migrated += r.Migrated
		}
		require.Equal(t, 1, migrated, "%v", reports)
		_, err := keys.KeyID(ctx, third)
		require.NoError(t, err)
	})

	t.Run("wipe secrets", func(t *testing.T) {
		candidates, err := svc.WipeCandidates(ctx)
		require.NoError(t, err)
		require.Contains(t, candidates, good)
		require.NotContains(t, candidates, bad, "not linked")

		c, err := svc.WipeOwnerSecrets(ctx, rem, good, false)
		require.NoError(t, err)
		require.True(t, c.TOTP)
		require.Equal(t, 6, c.Wallets)
		var mnemonic string
		require.NoError(t, db.QueryRow(ctx, `select mnemonic from owners where id = $1`, good).Scan(&mnemonic))
		require.NotEmpty(t, mnemonic, "the check changes nothing")

		_, err = svc.WipeOwnerSecrets(ctx, rem, bad, true)
		require.ErrorContains(t, err, "not linked")

		t.Run("a wallet that does not derive refuses the wipe", func(t *testing.T) {
			third := candidates[len(candidates)-1]
			require.NotEqual(t, good, third)
			_, err := db.Exec(ctx, `update hot_wallets set sequence = sequence + 1 where owner_id = $1 and blockchain = 'bitcoin'`, third)
			require.NoError(t, err)
			_, err = svc.WipeOwnerSecrets(ctx, rem, third, true)
			require.ErrorContains(t, err, "does not derive")
			require.NoError(t, db.QueryRow(ctx, `select mnemonic from owners where id = $1`, third).Scan(&mnemonic))
			require.NotEmpty(t, mnemonic)
			_, err = db.Exec(ctx, `update hot_wallets set sequence = sequence - 1 where owner_id = $1 and blockchain = 'bitcoin'`, third)
			require.NoError(t, err)
		})

		_, err = svc.WipeOwnerSecrets(ctx, rem, good, true)
		require.NoError(t, err)
		var pass, otpData, otpSecret pgtype.Text
		require.NoError(t, db.QueryRow(ctx, `select mnemonic, pass_phrase, otp_data, otp_secret from owners where id = $1`, good).
			Scan(&mnemonic, &pass, &otpData, &otpSecret))
		require.Empty(t, mnemonic)
		require.False(t, pass.Valid || otpData.Valid || otpSecret.Valid)

		candidates, err = svc.WipeCandidates(ctx)
		require.NoError(t, err)
		require.NotContains(t, candidates, good)

		// dv-signer stands for the owner: signing readiness and TOTP stay
		require.NoError(t, rem.Ready(ctx, good))
		sf, err := rem.SecondFactor(ctx, good)
		require.NoError(t, err)
		status, err := sf.Status(ctx)
		require.NoError(t, err)
		require.Equal(t, signer.TOTPConfirmed, status.State)

		// the next start does not migrate a wiped owner again: it is linked
		rep, err := svc.MigrateOwners(ctx, rem)
		require.NoError(t, err)
		require.Zero(t, rep.Migrated)
	})
}

// totpCode returns the RFC 6238 code (SHA-1, 6 digits) of the 30 second step.
func totpCode(t *testing.T, secret string, step int64) string {
	t.Helper()
	key, err := base32.StdEncoding.DecodeString(secret)
	require.NoError(t, err)
	mac := hmac.New(sha1.New, key)
	mac.Write(binary.BigEndian.AppendUint64(nil, uint64(step))) //nolint:gosec // test
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(sum[offset:])&0x7fffffff)%1_000_000)
}

type ownersOf map[uuid.UUID]*models.Owner

func (o ownersOf) GetByID(_ context.Context, id uuid.UUID) (*models.Owner, error) {
	if owner, ok := o[id]; ok {
		return owner, nil
	}
	return nil, fmt.Errorf("owner %s not found", id)
}
