package wallets

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/dv-net/dv-processing/internal/config"
	"github.com/dv-net/dv-processing/internal/models"
	"github.com/dv-net/dv-processing/internal/signer/reference"
	"github.com/dv-net/dv-processing/pkg/walletsdk"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

const testMnemonic = "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about"

type oneOwner struct{}

func (oneOwner) GetByID(_ context.Context, id uuid.UUID) (*models.Owner, error) {
	return &models.Owner{ID: id, Mnemonic: testMnemonic}, nil
}

func TestSignerAddressesTON(t *testing.T) {
	const ton = wconstants.BlockchainTypeTON
	mainnet := walletsdk.New(walletsdk.Config{})
	testnet := walletsdk.New(walletsdk.Config{TON: walletsdk.TonConfig{Network: "testnet"}})
	ctx := context.Background()

	keys := &AccountKeys{sdk: mainnet, signer: reference.New(oneOwner{}, false, mainnet)}
	got, err := keys.signerAddresses(ctx, uuid.New(), "k", ton, []int32{0, 1})
	require.NoError(t, err)
	// the vectors of pkg/walletsdk/ton, as Tonkeeper shows them
	require.Equal(t, []string{
		"UQBHyu-oZVDHRYQ1-rKlGqpHy5yAqanPBirEQNMNOmfHLtaT",
		"UQAockb65N9NqreZHrYfhipG94Q_gZYTBkV0mvaopLEEzOgi",
	}, got)

	_, err = keys.signerAddresses(ctx, uuid.New(), "k", ton, []int32{-1})
	require.Error(t, err)

	keys.signer = reference.New(oneOwner{}, false, testnet)
	_, err = keys.signerAddresses(ctx, uuid.New(), "k", ton, []int32{0})
	require.ErrorContains(t, err, "networks.testnet", "a signer of another network is refused")
}

func TestCheckWalletsEnabled(t *testing.T) {
	conf := &config.Config{}
	require.Error(t, checkWalletsEnabled(conf, wconstants.BlockchainTypeTON))
	require.NoError(t, checkWalletsEnabled(conf, wconstants.BlockchainTypeEthereum), "the others do not depend on enabled")
	conf.Blockchain.TON.Enabled = true
	require.NoError(t, checkWalletsEnabled(conf, wconstants.BlockchainTypeTON))
}
