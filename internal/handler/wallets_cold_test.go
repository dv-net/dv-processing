package handler

import (
	"testing"

	"github.com/stretchr/testify/require"

	commonv1 "github.com/dv-net/dv-processing/api/processing/common/v1"
	walletv1 "github.com/dv-net/dv-processing/api/processing/wallet/v1"
	"github.com/dv-net/dv-processing/internal/services/wallets"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

func TestColdWalletItems(t *testing.T) {
	t.Run("single blockchain form", func(t *testing.T) {
		items, err := coldWalletItems(&walletv1.AttachOwnerColdWalletsRequest{
			Blockchain: commonv1.Blockchain_BLOCKCHAIN_TRON, Addresses: []string{"T1"},
		})
		require.NoError(t, err)
		require.Equal(t, []wallets.ColdWalletsOfBlockchain{{Blockchain: wconstants.BlockchainTypeTron, Addresses: []string{"T1"}}}, items)
	})

	t.Run("items", func(t *testing.T) {
		items, err := coldWalletItems(&walletv1.AttachOwnerColdWalletsRequest{Items: []*walletv1.ColdWalletsOfBlockchain{
			{Blockchain: commonv1.Blockchain_BLOCKCHAIN_ETHEREUM, Addresses: []string{"0xa"}},
			{Blockchain: commonv1.Blockchain_BLOCKCHAIN_ARBITRUM},
		}})
		require.NoError(t, err)
		require.Equal(t, []wallets.ColdWalletsOfBlockchain{
			{Blockchain: wconstants.BlockchainTypeEthereum, Addresses: []string{"0xa"}},
			{Blockchain: wconstants.BlockchainTypeArbitrum},
		}, items)
	})

	t.Run("both forms are refused", func(t *testing.T) {
		_, err := coldWalletItems(&walletv1.AttachOwnerColdWalletsRequest{
			Blockchain: commonv1.Blockchain_BLOCKCHAIN_TRON,
			Items:      []*walletv1.ColdWalletsOfBlockchain{{Blockchain: commonv1.Blockchain_BLOCKCHAIN_ETHEREUM}},
		})
		require.Error(t, err)
	})

	t.Run("no blockchain is refused", func(t *testing.T) {
		_, err := coldWalletItems(&walletv1.AttachOwnerColdWalletsRequest{})
		require.Error(t, err)
	})
}
