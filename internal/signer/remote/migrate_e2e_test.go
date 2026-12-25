package remote_test

import (
	"context"
	"encoding/base32"
	"strings"
	"testing"
	"time"

	"github.com/dv-net/go-bip39"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/signer/reference"
	"github.com/dv-net/dv-processing/internal/signer/remote"
	"github.com/dv-net/dv-processing/pkg/walletsdk"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

// TestE2EMigrateOwner moves an owner created before dv-signer into it (see TestE2E for
// the environment). The file sorts before remote_e2e_test.go: TestE2E locks the vault.
func TestE2EMigrateOwner(t *testing.T) {
	conf := e2eConfig(t)
	ctx := context.Background()
	sdk := walletsdk.New(walletsdk.Config{})

	entropy, err := bip39.NewEntropy(128)
	require.NoError(t, err)
	mnemonic, err := bip39.NewMnemonic(entropy)
	require.NoError(t, err)

	ownerID := uuid.New()
	keys := keyIDs{}
	rem, err := remote.New(conf, keys, remote.Networks{EVMChainIDs: map[wconstants.BlockchainType]uint64{
		wconstants.BlockchainTypeEthereum:          1,
		wconstants.BlockchainTypeBinanceSmartChain: 56,
	}})
	require.NoError(t, err)

	// the addresses processing issued with the local signer
	loc := reference.New(owners{ownerID: {ID: ownerID, Mnemonic: mnemonic, PassPhrase: pgtype.Text{String: "pass", Valid: true}}}, false, sdk)
	local, err := loc.AccountKeys(ctx, ownerID)
	require.NoError(t, err)
	address := func(blockchain wconstants.BlockchainType, sequence uint32) string {
		chain, err := walletsdk.AccountChainOf(blockchain)
		require.NoError(t, err)
		for _, k := range local {
			if k.Chain == chain {
				a, err := sdk.AddressFromAccount(blockchain, k.AccountKey, sequence)
				require.NoError(t, err)
				return a
			}
		}
		t.Fatalf("no local key of %s", blockchain)
		return ""
	}
	wallets := []signer.MigratedWallet{
		{Blockchain: wconstants.BlockchainTypeBitcoin, Address: address(wconstants.BlockchainTypeBitcoin, 3), Sequence: 3},
		{Blockchain: wconstants.BlockchainTypeTron, Address: address(wconstants.BlockchainTypeTron, 2), Sequence: 2},
		{Blockchain: wconstants.BlockchainTypeEthereum, Address: address(wconstants.BlockchainTypeEthereum, 4), Sequence: 4},
		// not enabled in dv-signer: left out
		{Blockchain: wconstants.BlockchainTypePolygon, Address: address(wconstants.BlockchainTypePolygon, 5), Sequence: 5},
	}
	for _, b := range []wconstants.BlockchainType{
		wconstants.BlockchainTypeBitcoin, wconstants.BlockchainTypeTron,
		wconstants.BlockchainTypeEthereum, wconstants.BlockchainTypeBinanceSmartChain, wconstants.BlockchainTypePolygon,
	} {
		wallets = append(wallets, signer.MigratedWallet{Blockchain: b, Address: address(b, 0), Sequence: 0, Processing: true})
	}

	secret := []byte("0123456789")
	coldEth := "0x1111111111111111111111111111111111111111"
	coldBsc := "0x2222222222222222222222222222222222222222"
	coldTron := address(wconstants.BlockchainTypeTron, 900)
	migration := func() signer.Migration {
		return signer.Migration{
			OwnerID: ownerID, Mnemonic: []byte(mnemonic), Passphrase: []byte("pass"), TOTPSecret: secret,
			Wallets: wallets,
			Cold: map[wconstants.BlockchainType][]string{
				wconstants.BlockchainTypeEthereum:          {coldEth},
				wconstants.BlockchainTypeBinanceSmartChain: {coldBsc, coldEth},
				wconstants.BlockchainTypeTron:              {coldTron},
				wconstants.BlockchainTypePolygon:           {"0x3333333333333333333333333333333333333333"},
			},
		}
	}

	t.Run("an address that does not derive refuses the owner", func(t *testing.T) {
		bad := migration()
		bad.OwnerID = uuid.New()
		bad.Wallets = append([]signer.MigratedWallet{}, wallets...)
		bad.Wallets[0].Sequence = 4
		_, err := rem.MigrateOwner(ctx, bad)
		require.Error(t, err)
		require.NotErrorIs(t, err, signer.ErrUnavailable)
		require.Contains(t, err.Error(), "address mismatch")
		require.NotContains(t, err.Error(), strings.Fields(mnemonic)[0]+" ")
	})

	res, err := rem.MigrateOwner(ctx, migration())
	require.NoError(t, err)
	require.False(t, res.AlreadyImported)
	require.NotEmpty(t, res.KeyID)

	t.Run("account keys are the local ones", func(t *testing.T) {
		require.Len(t, res.Keys, len(local))
		for _, k := range res.Keys {
			require.Equal(t, res.KeyID, k.KeyID)
			require.Equal(t, accountKey(local, k.Chain, k.AddressType), k.AccountKey)
		}
	})

	t.Run("cold lists: one per chain, evm merged, disabled networks left out", func(t *testing.T) {
		lists := map[string][]string{}
		for _, l := range res.ColdLists {
			require.Equal(t, uint64(1), l.Version)
			require.False(t, l.ActiveFrom.After(time.Now()), "active immediately")
			lists[l.Chain] = l.Addresses
		}
		require.Len(t, lists, 2)
		require.ElementsMatch(t, []string{coldEth, coldBsc}, lists[signer.ColdListChain(wconstants.BlockchainTypeEthereum)])
		require.Equal(t, []string{coldTron}, lists[signer.ColdListChain(wconstants.BlockchainTypeTron)])
	})

	t.Run("a retry returns the same key", func(t *testing.T) {
		again, err := rem.MigrateOwner(ctx, migration())
		require.NoError(t, err)
		require.True(t, again.AlreadyImported)
		require.Equal(t, res.KeyID, again.KeyID)
		require.Len(t, again.ColdLists, len(res.ColdLists))
	})

	t.Run("another mnemonic for the owner is refused", func(t *testing.T) {
		other := migration()
		other.Passphrase = []byte("other")
		_, err := rem.MigrateOwner(ctx, other)
		require.Error(t, err)
		require.NotErrorIs(t, err, signer.ErrUnavailable)
	})

	keys[ownerID] = res.KeyID

	t.Run("bindings: processing wallets of enabled networks", func(t *testing.T) {
		n, err := rem.SyncProcessingWallets(ctx, ownerID, map[wconstants.BlockchainType]uint32{
			wconstants.BlockchainTypeBitcoin: 0, wconstants.BlockchainTypeTron: 0,
			wconstants.BlockchainTypeEthereum: 0, wconstants.BlockchainTypeBinanceSmartChain: 0,
		})
		require.NoError(t, err)
		require.Zero(t, n, "all bound by the migration")
	})

	t.Run("the confirmed TOTP is moved", func(t *testing.T) {
		sf, err := rem.SecondFactor(ctx, ownerID)
		require.NoError(t, err)
		st, err := sf.Status(ctx)
		require.NoError(t, err)
		require.Equal(t, signer.TOTPConfirmed, st.State)
		code, err := totpCode(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(secret), time.Now())
		require.NoError(t, err)
		require.NoError(t, sf.Verify(ctx, code))
	})

	require.NoError(t, rem.Ready(ctx, ownerID))
}
