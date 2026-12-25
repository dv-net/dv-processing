package remote_test

import (
	"context"
	"encoding/hex"
	"testing"

	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/btcutil/hdkeychain"
	"github.com/btcsuite/btcd/chaincfg"
	signerv1 "github.com/dv-net/dv-signer/api/signer/v1"
	"github.com/dv-net/dv-signer/pkg/attest"
	"github.com/dv-net/dv-signer/pkg/importseal"
	"github.com/dv-net/go-bip39"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/signer/remote"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

// TestE2ECreateSealed creates a key from a mnemonic sealed by the client (dv-merchant), as
// OwnerService.PrepareCreate and Create do: processing never sees the mnemonic. See TestE2E
// for the environment; the file sorts before remote_e2e_test.go, which locks the vault.
func TestE2ECreateSealed(t *testing.T) {
	conf := e2eConfig(t)
	ctx := context.Background()
	rem, err := remote.New(conf, keyIDs{}, remote.Networks{EVMChainIDs: map[wconstants.BlockchainType]uint64{wconstants.BlockchainTypeEthereum: 1}})
	require.NoError(t, err)

	entropy, err := bip39.NewEntropy(256)
	require.NoError(t, err)
	mnemonic, err := bip39.NewMnemonic(entropy)
	require.NoError(t, err)

	ik, err := rem.ImportKey(ctx)
	require.NoError(t, err)
	identity, err := conf.Identity()
	require.NoError(t, err)
	require.Equal(t, []byte(identity), ik.Identity)

	// what the client does: check the import key with its pinned identity key, seal
	content := attest.ImportKey{ID: ik.ID, ExpiresAt: ik.ExpiresAt.Unix()}
	copy(content.PublicKey[:], ik.PublicKey)
	msg, err := content.Message()
	require.NoError(t, err)
	require.NoError(t, attest.Verify(identity, msg, ik.Signature))

	seal := func(ownerID uuid.UUID) *signer.SealedMnemonic {
		payload, err := proto.Marshal(&signerv1.ImportPayload{Mnemonic: []byte(mnemonic)})
		require.NoError(t, err)
		enc, blob, err := importseal.Seal(ik.PublicKey, ik.ID, ownerID.String(), payload)
		require.NoError(t, err)
		return &signer.SealedMnemonic{ImportKeyID: ik.ID, EncapsulatedKey: enc, Blob: blob}
	}

	ownerID := uuid.New()
	sealed := seal(ownerID)

	t.Run("a blob sealed for another owner is refused", func(t *testing.T) {
		_, err := rem.CreateKey(ctx, signer.CreateKeyRequest{OwnerID: uuid.New(), Sealed: sealed})
		require.Error(t, err)
		require.NotErrorIs(t, err, signer.ErrUnavailable)
	})

	created, err := rem.CreateKey(ctx, signer.CreateKeyRequest{OwnerID: ownerID, Sealed: sealed})
	require.NoError(t, err)
	require.Len(t, created.Keys, 12)
	require.Equal(t, masterFingerprint(t, mnemonic, ""), created.MasterFingerprint)

	t.Run("a retry returns the same key", func(t *testing.T) {
		again, err := rem.CreateKey(ctx, signer.CreateKeyRequest{OwnerID: ownerID, Sealed: seal(ownerID)})
		require.NoError(t, err)
		require.Equal(t, created, again)
	})
}

// masterFingerprint is the BIP32 master key fingerprint of the mnemonic, as dv-signer gives it.
func masterFingerprint(t *testing.T, mnemonic, passphrase string) string {
	t.Helper()
	master, err := hdkeychain.NewMaster(bip39.NewSeed(mnemonic, passphrase), &chaincfg.MainNetParams)
	require.NoError(t, err)
	pub, err := master.ECPubKey()
	require.NoError(t, err)
	return hex.EncodeToString(btcutil.Hash160(pub.SerializeCompressed())[:4])
}
