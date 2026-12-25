package eproxy

import (
	"testing"

	"github.com/dv-net/dv-processing/pkg/utils"
	"github.com/dv-net/dv-processing/pkg/walletsdk/ton"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	trxv2 "github.com/dv-net/dv-proto/gen/go/eproxy/transactions/v2"
	"github.com/stretchr/testify/require"
)

const tonTestMnemonic = "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about"

func TestNormalizeTONTransactions(t *testing.T) {
	for _, chainParams := range []*ton.ChainParams{&ton.MainNetParams, &ton.TestNetParams} {
		sdk := ton.NewWalletSDK(chainParams)
		stored, err := sdk.AddressWallet(tonTestMnemonic, "", 0)
		require.NoError(t, err)
		parsed, err := ton.ParseAddress(stored)
		require.NoError(t, err)
		raw := parsed.RawString()

		jettonMaster := "0:b113a994b5024a16719f69139328eb759596c38a25f59028b146fecdc3621dfe"
		tx := &trxv2.Transaction{
			AddressFrom:    utils.Pointer(raw),
			AddressTo:      utils.Pointer(raw),
			AdditionalData: &trxv2.AdditionalData{Ton: &trxv2.TonAdditionalDataFull{Account: raw}},
			Events: []*trxv2.Event{{
				AssetIdentifier: utils.Pointer(jettonMaster),
				AddressFrom:     utils.Pointer("garbage"),
				AddressTo:       utils.Pointer(raw),
			}},
		}

		svc := &Service{ton: sdk}
		svc.normalizeTransactions(wconstants.BlockchainTypeTON, tx, nil)

		require.Equal(t, stored, tx.GetAddressFrom())
		require.Equal(t, stored, tx.GetAddressTo())
		require.Equal(t, stored, tx.GetAdditionalData().GetTon().GetAccount())
		require.Equal(t, stored, tx.Events[0].GetAddressTo())
		require.Equal(t, "garbage", tx.Events[0].GetAddressFrom(), "unparsable address is kept")
		require.Equal(t, jettonMaster, tx.Events[0].GetAssetIdentifier(), "asset identifier is kept")
	}
}

func TestNormalizeTransactionsSkipsOtherBlockchains(t *testing.T) {
	raw := "0:b113a994b5024a16719f69139328eb759596c38a25f59028b146fecdc3621dfe"
	tx := &trxv2.Transaction{AddressTo: utils.Pointer(raw)}

	svc := &Service{ton: ton.NewWalletSDK(&ton.MainNetParams)}
	svc.normalizeTransactions(wconstants.BlockchainTypeTron, tx)

	require.Equal(t, raw, tx.GetAddressTo())
}
