package remote_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"math/big"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"connectrpc.com/connect"
	signerv1 "github.com/dv-net/dv-signer/api/signer/v1"
	"github.com/dv-net/dv-signer/api/signer/v1/signerv1connect"

	"github.com/fbsobreira/gotron-sdk/pkg/address"
	"github.com/fbsobreira/gotron-sdk/pkg/proto/core"
	"github.com/ltcsuite/ltcd/ltcutil"
	ltctxscript "github.com/ltcsuite/ltcd/txscript"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/chaincfg"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
	"github.com/dv-net/go-bip39"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/dv-net/dv-processing/internal/config"
	"github.com/dv-net/dv-processing/internal/models"
	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/signer/reference"
	"github.com/dv-net/dv-processing/internal/signer/remote"
	"github.com/dv-net/dv-processing/pkg/walletsdk"
	"github.com/dv-net/dv-processing/pkg/walletsdk/btc"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

// The end-to-end test runs against a real dv-signer (mainnet networks, evm_chain_ids
// 1 and 56, refund_without_totp: true, vault unlocked) when DV_SIGNER_E2E_ADDR is set:
//
//	DV_SIGNER_E2E_ADDR=127.0.0.1:19443 DV_SIGNER_E2E_CERT=processing.pem \
//	DV_SIGNER_E2E_KEY=processing.key DV_SIGNER_E2E_PIN=<sha256 spki hex> \
//	DV_SIGNER_E2E_IDENTITY=<identity public key hex> go test ./internal/signer/remote/ -run E2E -v
//
// It compares every remote signature with the local signer over the same mnemonic.

type keyIDs map[uuid.UUID]string

func (k keyIDs) KeyID(_ context.Context, ownerID uuid.UUID) (string, error) {
	id, ok := k[ownerID]
	if !ok {
		return "", signer.ErrNoKey
	}
	return id, nil
}

type owners map[uuid.UUID]*models.Owner

func (o owners) GetByID(_ context.Context, id uuid.UUID) (*models.Owner, error) {
	owner, ok := o[id]
	if !ok {
		return nil, errors.New("not found")
	}
	return owner, nil
}

func e2eConfig(t *testing.T) config.Signer {
	t.Helper()
	addr := os.Getenv("DV_SIGNER_E2E_ADDR")
	if addr == "" {
		t.Skip("DV_SIGNER_E2E_ADDR is not set")
	}
	return config.Signer{
		Mode:              "remote",
		Addr:              addr,
		CertFile:          os.Getenv("DV_SIGNER_E2E_CERT"),
		KeyFile:           os.Getenv("DV_SIGNER_E2E_KEY"),
		ServerPin:         os.Getenv("DV_SIGNER_E2E_PIN"),
		IdentityPublicKey: os.Getenv("DV_SIGNER_E2E_IDENTITY"),
		Timeout:           30 * time.Second,
	}
}

func TestE2E(t *testing.T) {
	conf := e2eConfig(t)
	ctx := context.Background()
	sdk := walletsdk.New(walletsdk.Config{})

	entropy, err := bip39.NewEntropy(128)
	require.NoError(t, err)
	mnemonic, err := bip39.NewMnemonic(entropy)
	require.NoError(t, err)

	ownerID := uuid.New()
	keys := keyIDs{}
	evmChainIDs := map[wconstants.BlockchainType]uint64{
		wconstants.BlockchainTypeEthereum:          1,
		wconstants.BlockchainTypeBinanceSmartChain: 56,
	}
	rem, err := remote.New(conf, keys, remote.Networks{EVMChainIDs: evmChainIDs, TON: true})
	require.NoError(t, err)
	loc := reference.New(owners{ownerID: {ID: ownerID, Mnemonic: mnemonic, PassPhrase: pgtype.Text{String: "pass", Valid: true}}}, false, sdk)

	require.NoError(t, rem.Check(ctx))
	require.ErrorIs(t, rem.Ready(ctx, ownerID), signer.ErrNoKey, "an owner without a dv-signer key is not ready")

	t.Run("an unreachable signer is unavailable, not locked", func(t *testing.T) {
		c := conf
		c.Addr = "127.0.0.1:1"
		down, err := remote.New(c, keys, remote.Networks{})
		require.NoError(t, err)
		probe := uuid.New()
		keys[probe] = "probe" // Ready needs a key before it asks dv-signer
		err = down.Ready(ctx, probe)
		require.ErrorIs(t, err, signer.ErrUnavailable)
		require.NotErrorIs(t, err, signer.ErrLocked)
	})

	t.Run("check refuses another identity", func(t *testing.T) {
		c := conf
		c.IdentityPublicKey = "b4d177a880c01840e5d4b3568d4a7232ea6ead3684b23de5453e5b31ae3e4700"
		other, err := remote.New(c, keys, remote.Networks{})
		require.NoError(t, err)
		require.Error(t, other.Check(ctx))
	})

	t.Run("pin mismatch is refused", func(t *testing.T) {
		c := conf
		c.ServerPin = "00" + conf.ServerPin[2:]
		other, err := remote.New(c, keys, remote.Networks{})
		require.NoError(t, err)
		require.ErrorIs(t, other.Check(ctx), signer.ErrUnavailable)
	})

	createdKey, err := rem.CreateKey(ctx, signer.CreateKeyRequest{OwnerID: ownerID, Mnemonic: mnemonic, Passphrase: "pass"})
	require.NoError(t, err)
	require.Len(t, createdKey.Keys, 12)
	require.Equal(t, masterFingerprint(t, mnemonic, "pass"), createdKey.MasterFingerprint)
	created := createdKey.Keys
	keys[ownerID] = created[0].KeyID
	require.NoError(t, rem.Ready(ctx, ownerID))

	t.Run("account keys equal the local ones", func(t *testing.T) {
		want, err := loc.AccountKeys(ctx, ownerID)
		require.NoError(t, err)

		got, err := rem.AccountKeys(ctx, ownerID)
		require.NoError(t, err)
		require.Equal(t, created, got)
		require.Len(t, got, len(want))
		for i := range want {
			require.Equal(t, want[i].AccountKey, got[i].AccountKey)
			require.NotEmpty(t, got[i].Signature)
		}
	})

	t.Run("create key is idempotent per owner", func(t *testing.T) {
		again, err := rem.CreateKey(ctx, signer.CreateKeyRequest{OwnerID: ownerID, Mnemonic: mnemonic, Passphrase: "pass"})
		require.NoError(t, err)
		require.Equal(t, created, again.Keys)
	})

	t.Run("processing wallet bindings", func(t *testing.T) {
		require.NoError(t, rem.RegisterProcessingWallet(ctx, ownerID, wconstants.BlockchainTypeTron, 0))
		require.NoError(t, rem.RegisterProcessingWallet(ctx, ownerID, wconstants.BlockchainTypeEthereum, 0))
		require.Error(t, rem.RegisterProcessingWallet(ctx, ownerID, wconstants.BlockchainTypeTron, 4))
	})

	t.Run("an evm network enabled after the owner was created", func(t *testing.T) {
		// the owner is created while only Ethereum is enabled in processing
		later := uuid.New()
		ethOnly, err := remote.New(conf, keys, remote.Networks{EVMChainIDs: map[wconstants.BlockchainType]uint64{wconstants.BlockchainTypeEthereum: 1}})
		require.NoError(t, err)
		laterKey, err := ethOnly.CreateKey(ctx, signer.CreateKeyRequest{OwnerID: later, Mnemonic: mnemonic, Passphrase: "other"})
		require.NoError(t, err)
		laterKeys := laterKey.Keys
		keys[later] = laterKeys[0].KeyID

		payout, err := evmAddress(sdk, laterKeys, 0)
		require.NoError(t, err)
		to := common.HexToAddress("0x6666666666666666666666666666666666666666")
		signBSC := func() error {
			_, err := rem.SignEVM(ctx, signer.EVMRequest{
				Context:  signer.Context{OwnerID: later, RequestID: uuid.NewString(), Purpose: signer.PurposePayout},
				From:     payout,
				Sequence: 0,
				Tx: types.NewTx(&types.DynamicFeeTx{ChainID: big.NewInt(56), Nonce: 1, Gas: 21_000, To: &to, Value: big.NewInt(1),
					GasFeeCap: big.NewInt(30_000_000_000), GasTipCap: big.NewInt(1_000_000_000)}),
			})
			return err
		}
		require.ErrorIs(t, signBSC(), signer.ErrPolicyDenied, "no binding in BSC yet")

		// BSC and TON enabled: the start of processing syncs the bindings
		all := map[wconstants.BlockchainType]uint32{}
		for _, b := range wconstants.AllBlockchains {
			all[b] = 0
		}
		n, err := rem.SyncProcessingWallets(ctx, later, all)
		require.NoError(t, err)
		require.Equal(t, 2, n, "only BSC and TON were missing")
		require.NoError(t, signBSC())

		n, err = rem.SyncProcessingWallets(ctx, later, all)
		require.NoError(t, err)
		require.Zero(t, n)

		all[wconstants.BlockchainTypeBinanceSmartChain] = 3
		_, err = rem.SyncProcessingWallets(ctx, later, all)
		require.Error(t, err, "a binding with another sequence")
	})

	t.Run("evm", func(t *testing.T) {
		hot, err := evmAddress(sdk, created, 7)
		require.NoError(t, err)
		processing, err := evmAddress(sdk, created, 0)
		require.NoError(t, err)
		ext := common.HexToAddress("0x1111111111111111111111111111111111111111")

		cases := []struct {
			name     string
			sequence uint32
			to       common.Address
			owned    *signer.Derivation
			purpose  signer.Purpose
			denied   bool
		}{
			{"between hot wallets (a new deposit)", 5, hot, &signer.Derivation{Blockchain: wconstants.BlockchainTypeEthereum, Sequence: 7}, signer.PurposeSweep, true},
			{"gas top-up from the processing wallet", 0, hot, &signer.Derivation{Blockchain: wconstants.BlockchainTypeEthereum, Sequence: 7}, signer.PurposeGasTopUp, false},
			{"sweep to the processing wallet without the cold list", 5, processing, &signer.Derivation{Blockchain: wconstants.BlockchainTypeEthereum}, signer.PurposeSweep, true},
			{"payout from the processing wallet", 0, ext, nil, signer.PurposePayout, false},
			{"withdrawal from a hot wallet without approval", 5, ext, nil, signer.PurposeWithdrawal, true},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				tx := types.NewTx(&types.DynamicFeeTx{
					ChainID: big.NewInt(1), Nonce: 3, Gas: 21_000, To: &tc.to, Value: big.NewInt(1),
					GasFeeCap: big.NewInt(30_000_000_000), GasTipCap: big.NewInt(1_000_000_000),
				})
				from, err := evmAddress(sdk, created, tc.sequence)
				require.NoError(t, err)
				req := signer.EVMRequest{
					Context:  signer.Context{OwnerID: ownerID, RequestID: uuid.NewString(), Purpose: tc.purpose, OwnedDestination: tc.owned},
					From:     from,
					Sequence: tc.sequence,
					Tx:       tx,
				}

				got, err := rem.SignEVM(ctx, req)
				if tc.denied {
					var pe *signer.PolicyError
					require.ErrorAs(t, err, &pe, "%v", err)
					require.ErrorIs(t, err, signer.ErrPolicyDenied)
					return
				}
				require.NoError(t, err)

				want, err := loc.SignEVM(ctx, req)
				require.NoError(t, err)
				require.Equal(t, want.Hash(), got.Hash(), "remote and local signatures must be equal")
			})
		}
	})

	t.Run("bitcoin", func(t *testing.T) {
		for _, addrType := range []btc.AddressType{btc.AddressTypeP2WPKH, btc.AddressTypeP2PKH, btc.AddressTypeP2TR} {
			t.Run(string(addrType), func(t *testing.T) {
				denied := btcSweep(t, sdk, created, ownerID, string(addrType), 0)
				_, err := rem.SignBitcoinLike(ctx, denied)
				require.ErrorIs(t, err, signer.ErrPolicyDenied, "hot -> processing needs the cold list")

				_, err = rem.SignBitcoinLike(ctx, btcSweep(t, sdk, created, ownerID, string(addrType), 8))
				require.ErrorIs(t, err, signer.ErrPolicyDenied, "hot -> another hot would be a new deposit")

				// consolidation of the same address
				req := btcSweep(t, sdk, created, ownerID, string(addrType), 3)

				fetched := 0
				prev := req.FetchPrevTx
				req.FetchPrevTx = func(ctx context.Context, txid string) ([]byte, error) {
					fetched++
					return prev(ctx, txid)
				}

				got, err := rem.SignBitcoinLike(ctx, req)
				require.NoError(t, err)
				if addrType == btc.AddressTypeP2PKH {
					require.Equal(t, 1, fetched, "the previous transaction is fetched once for P2PKH")
				} else {
					require.Zero(t, fetched)
				}

				want, err := loc.SignBitcoinLike(ctx, req)
				require.NoError(t, err)
				require.Equal(t, hex.EncodeToString(want), hex.EncodeToString(got), "remote and local signatures must be equal")
			})
		}
	})

	t.Run("bitcoin refund to the deposit sender", func(t *testing.T) {
		key := accountKey(created, walletsdk.AccountChainBitcoin, string(btc.AddressTypeP2WPKH))
		depositAddr, err := sdk.AddressFromAccount(wconstants.BlockchainTypeBitcoin, key, 6)
		require.NoError(t, err)
		scriptOf := func(a string) []byte {
			addr, err := btcutil.DecodeAddress(a, &chaincfg.MainNetParams)
			require.NoError(t, err)
			script, err := txscript.PayToAddrScript(addr)
			require.NoError(t, err)
			return script
		}
		sender := "bc1qw508d6qejxtdg4y5r3zarvary0c5xw7kv8f3t4"
		other := "bc1qar0srrr7xfkvy5l643lydnw9re59gtzzwf5mdq"

		txs := map[string][]byte{}
		store := func(tx *wire.MsgTx) chainhash.Hash {
			var b bytes.Buffer
			require.NoError(t, tx.Serialize(&b))
			h := tx.TxHash()
			txs[h.String()] = b.Bytes()
			return h
		}
		funding := wire.NewMsgTx(2)
		funding.AddTxIn(wire.NewTxIn(wire.NewOutPoint(&chainhash.Hash{7}, 0), nil, nil))
		funding.AddTxOut(wire.NewTxOut(500_000, scriptOf(sender)))
		fundingHash := store(funding)
		deposit := wire.NewMsgTx(2)
		deposit.AddTxIn(wire.NewTxIn(wire.NewOutPoint(&fundingHash, 0), nil, nil))
		deposit.AddTxOut(wire.NewTxOut(300_000, scriptOf(depositAddr)))
		depositHash := store(deposit)

		refund := func(to string) signer.BitcoinLikeRequest {
			tx := wire.NewMsgTx(2)
			tx.AddTxIn(wire.NewTxIn(wire.NewOutPoint(&depositHash, 0), nil, nil))
			tx.AddTxOut(wire.NewTxOut(299_000, scriptOf(to)))
			var buf bytes.Buffer
			require.NoError(t, tx.Serialize(&buf))
			return signer.BitcoinLikeRequest{
				Context:    signer.Context{OwnerID: ownerID, RequestID: uuid.NewString(), Purpose: signer.PurposeRefund, RefundSourceTx: depositHash.String()},
				Blockchain: wconstants.BlockchainTypeBitcoin,
				UnsignedTx: buf.Bytes(),
				Inputs: []signer.BitcoinLikeInput{{
					Derivation: signer.Derivation{Blockchain: wconstants.BlockchainTypeBitcoin, AddressType: string(btc.AddressTypeP2WPKH), Sequence: 6},
					Amount:     300_000, PkScript: scriptOf(depositAddr),
				}},
				Outputs: []signer.BitcoinLikeOutput{{Address: to}},
				FetchPrevTx: func(_ context.Context, txid string) ([]byte, error) {
					if b, ok := txs[txid]; ok {
						return b, nil
					}
					return nil, errors.New("unknown transaction")
				},
			}
		}

		// no TOTP and no rate limit: dv-signer proves the sender by hashes
		for range 2 {
			req := refund(sender)
			got, err := rem.SignBitcoinLike(ctx, req)
			require.NoError(t, err)
			want, err := loc.SignBitcoinLike(ctx, req)
			require.NoError(t, err)
			require.Equal(t, hex.EncodeToString(want), hex.EncodeToString(got))
		}

		var pe *signer.PolicyError
		_, err = rem.SignBitcoinLike(ctx, refund(other))
		require.ErrorAs(t, err, &pe)
		require.Equal(t, "refund.not_to_sender", pe.Rule)
	})

	t.Run("evm refund without totp is rate limited", func(t *testing.T) {
		from, err := evmAddress(sdk, created, 9)
		require.NoError(t, err)
		to := common.HexToAddress("0x5555555555555555555555555555555555555555")
		refund := func(requestID string, nonce uint64) error {
			_, err := rem.SignEVM(ctx, signer.EVMRequest{
				Context:  signer.Context{OwnerID: ownerID, RequestID: requestID, Purpose: signer.PurposeRefund},
				From:     from,
				Sequence: 9,
				Tx: types.NewTx(&types.DynamicFeeTx{ChainID: big.NewInt(56), Nonce: nonce, Gas: 21_000, To: &to, Value: big.NewInt(1),
					GasFeeCap: big.NewInt(30_000_000_000), GasTipCap: big.NewInt(1_000_000_000)}),
			})
			return err
		}
		first := uuid.NewString()
		require.NoError(t, refund(first, 1))
		require.NoError(t, refund(first, 1), "re-signing the same refund takes no slot")

		err = refund(uuid.NewString(), 2)
		require.ErrorIs(t, err, signer.ErrUnavailable, "the next refund waits for the slot")
		require.NotErrorIs(t, err, signer.ErrPolicyDenied)

		var pe *signer.PolicyError
		require.ErrorAs(t, refund(first, 3), &pe)
		require.Equal(t, "refund.already_used", pe.Rule)
	})

	t.Run("tron", func(t *testing.T) {
		tronKey := accountKey(created, walletsdk.AccountChainTron, "")
		from, err := sdk.AddressFromAccount(wconstants.BlockchainTypeTron, tronKey, 6)
		require.NoError(t, err)
		to, err := sdk.AddressFromAccount(wconstants.BlockchainTypeTron, tronKey, 4)
		require.NoError(t, err)
		processing, err := sdk.AddressFromAccount(wconstants.BlockchainTypeTron, tronKey, 0)
		require.NoError(t, err)

		toProcessing := signer.TronRequest{
			Context: signer.Context{
				OwnerID: ownerID, RequestID: uuid.NewString(), Purpose: signer.PurposeSweep,
				OwnedDestination: &signer.Derivation{Blockchain: wconstants.BlockchainTypeTron},
			},
			From: from, Sequence: 6, Tx: tronTransfer(t, from, processing),
		}
		_, err = rem.SignTron(ctx, toProcessing)
		require.ErrorIs(t, err, signer.ErrPolicyDenied, "hot -> processing needs the cold list")

		hotToHot := signer.TronRequest{
			Context: signer.Context{
				OwnerID: ownerID, RequestID: uuid.NewString(), Purpose: signer.PurposeSweep,
				OwnedDestination: &signer.Derivation{Blockchain: wconstants.BlockchainTypeTron, Sequence: 4},
			},
			From: from, Sequence: 6, Tx: tronTransfer(t, from, to),
		}
		_, err = rem.SignTron(ctx, hotToHot)
		require.ErrorIs(t, err, signer.ErrPolicyDenied, "hot -> another hot would be a new deposit")

		// TRX for fees from the processing wallet to a hot address
		req := signer.TronRequest{
			Context: signer.Context{
				OwnerID: ownerID, RequestID: uuid.NewString(), Purpose: signer.PurposeGasTopUp,
				OwnedDestination: &signer.Derivation{Blockchain: wconstants.BlockchainTypeTron, Sequence: 4},
			},
			From:     processing,
			Sequence: 0,
			Tx:       tronTransfer(t, processing, to),
		}
		got, err := rem.SignTron(ctx, req)
		require.NoError(t, err)
		require.NoError(t, signer.CheckSignedTron(req.Tx, got, processing))

		want, err := loc.SignTron(ctx, req)
		require.NoError(t, err)
		require.Equal(t, want.GetSignature(), got.GetSignature(), "remote and local signatures must be equal")
	})

	t.Run("dogecoin payout needs the previous transaction", func(t *testing.T) {
		req := dogePayout(t, sdk, created, ownerID)
		got, err := rem.SignBitcoinLike(ctx, req)
		require.NoError(t, err)
		want, err := loc.SignBitcoinLike(ctx, req)
		require.NoError(t, err)
		require.Equal(t, hex.EncodeToString(want), hex.EncodeToString(got))

		req.FetchPrevTx = nil
		_, err = rem.SignBitcoinLike(ctx, req)
		require.Error(t, err)
	})

	t.Run("totp and an approved withdrawal", func(t *testing.T) {
		sf, err := rem.SecondFactor(ctx, ownerID)
		require.NoError(t, err)
		require.NotNil(t, sf)

		st, err := sf.Status(ctx)
		require.NoError(t, err)
		require.Equal(t, signer.TOTPNone, st.State)

		secret, err := sf.Enroll(ctx, ownerID.String())
		require.NoError(t, err)
		again, err := sf.Enroll(ctx, ownerID.String())
		require.NoError(t, err)
		require.Equal(t, secret, again, "a pending secret is returned again")
		st, err = sf.Status(ctx)
		require.NoError(t, err)
		require.Equal(t, signer.TOTPPending, st.State)

		var pe *signer.PolicyError
		err = sf.Verify(ctx, "123456")
		require.ErrorAs(t, err, &pe)
		require.Equal(t, signer.TOTPNotConfirmed, pe.Rule)

		now := time.Now()
		code, err := totpCode(secret, now)
		require.NoError(t, err)
		require.NoError(t, sf.Confirm(ctx, code))
		st, err = sf.Status(ctx)
		require.NoError(t, err)
		require.Equal(t, signer.TOTPConfirmed, st.State)

		_, err = sf.Enroll(ctx, ownerID.String())
		require.ErrorAs(t, err, &pe)
		require.Equal(t, signer.TOTPAlreadyConfirmed, pe.Rule)

		// a verified code is not consumed
		require.NoError(t, sf.Verify(ctx, code))
		require.NoError(t, sf.Verify(ctx, code))

		// the next time step: the confirmation consumed this one
		next, err := totpCode(secret, now.Add(30*time.Second))
		require.NoError(t, err)

		ext := common.HexToAddress("0x2222222222222222222222222222222222222222")
		requestID := uuid.NewString()
		w := signer.Withdrawal{
			RequestID:   requestID,
			Blockchain:  wconstants.BlockchainTypeEthereum,
			From:        signer.Derivation{Blockchain: wconstants.BlockchainTypeEthereum, Sequence: 5},
			Destination: ext.Hex(),
			Amount:      big.NewInt(1000),
			Code:        code,
		}
		_, err = sf.ApproveWithdrawal(ctx, w)
		require.ErrorAs(t, err, &pe)
		require.Equal(t, signer.TOTPReplayed, pe.Rule)

		w.Code = next
		expires, err := sf.ApproveWithdrawal(ctx, w)
		require.NoError(t, err)
		require.True(t, expires.After(time.Now()))

		from, err := evmAddress(sdk, created, 5)
		require.NoError(t, err)
		sign := func(value int64, nonce uint64) (*types.Transaction, error) {
			return rem.SignEVM(ctx, signer.EVMRequest{
				Context:  signer.Context{OwnerID: ownerID, RequestID: requestID, Purpose: signer.PurposeWithdrawal},
				From:     from,
				Sequence: 5,
				Tx: types.NewTx(&types.DynamicFeeTx{ChainID: big.NewInt(1), Nonce: nonce, Gas: 21_000, To: &ext, Value: big.NewInt(value),
					GasFeeCap: big.NewInt(30_000_000_000), GasTipCap: big.NewInt(1_000_000_000)}),
			})
		}

		_, err = sign(1001, 4)
		require.ErrorAs(t, err, &pe, "more than approved")
		require.Equal(t, "withdrawal.mismatch", pe.Rule)

		// less than approved: a native refund pays the fee from the amount
		_, err = sign(990, 4)
		require.NoError(t, err)

		_, err = sign(990, 5)
		require.ErrorAs(t, err, &pe, "the approval is bound to its first transaction")
		require.Equal(t, "withdrawal.already_used", pe.Rule)

		// cold lists: each attestation consumes a time step, so wait for the next one
		lastStep := now.Unix()/30 + 1
		nextCode := func() string {
			for time.Now().Unix()/30 < lastStep {
				time.Sleep(time.Second)
			}
			lastStep++
			c, err := totpCode(secret, time.Unix(lastStep*30, 0))
			require.NoError(t, err)
			return c
		}

		cold := common.HexToAddress("0x3333333333333333333333333333333333333333")
		processing, err := evmAddress(sdk, created, 0)
		require.NoError(t, err)
		list1, err := sf.AttestColdWallets(ctx, wconstants.BlockchainTypeBinanceSmartChain, []string{cold.Hex(), processing.Hex()}, nextCode())
		require.NoError(t, err)
		require.Equal(t, "evm", list1.Chain)
		require.True(t, list1.Contains(wconstants.BlockchainTypeEthereum, cold.Hex()))
		require.True(t, list1.Active(time.Now()))

		signTo := func(to common.Address, list *signer.ColdList, purpose signer.Purpose, owned *signer.Derivation) error {
			_, err := rem.SignEVM(ctx, signer.EVMRequest{
				Context:  signer.Context{OwnerID: ownerID, RequestID: uuid.NewString(), Purpose: purpose, OwnedDestination: owned, ColdList: list},
				From:     from,
				Sequence: 5,
				Tx: types.NewTx(&types.DynamicFeeTx{ChainID: big.NewInt(56), Nonce: 1, Gas: 21_000, To: &to, Value: big.NewInt(1),
					GasFeeCap: big.NewInt(30_000_000_000), GasTipCap: big.NewInt(1_000_000_000)}),
			})
			return err
		}
		toProcessing := &signer.Derivation{Blockchain: wconstants.BlockchainTypeBinanceSmartChain}

		require.NoError(t, signTo(cold, list1, signer.PurposeColdTransfer, nil), "hot -> cold on the list")
		require.NoError(t, signTo(processing, list1, signer.PurposeSweep, toProcessing), "hot -> processing on the list")
		require.ErrorAs(t, signTo(cold, nil, signer.PurposeColdTransfer, nil), &pe, "hot -> cold without a list")

		list2, err := sf.AttestColdWallets(ctx, wconstants.BlockchainTypeEthereum, []string{cold.Hex()}, nextCode())
		require.NoError(t, err)
		require.Equal(t, list1.Version+1, list2.Version)

		require.ErrorAs(t, signTo(cold, list1, signer.PurposeColdTransfer, nil), &pe, "the replaced list")
		require.Equal(t, "cold_list.stale_version", pe.Rule)
		err = signTo(processing, list2, signer.PurposeSweep, toProcessing)
		require.ErrorAs(t, err, &pe, "processing is no longer on the list")
		require.NoError(t, signTo(cold, list2, signer.PurposeColdTransfer, nil))

		err = sf.Verify(ctx, "000000")
		if errors.As(err, &pe) {
			require.Equal(t, signer.TOTPInvalid, pe.Rule)
		} else {
			require.NoError(t, err, "000000 happened to be the current code")
		}
	})

	t.Run("an owner without a key is not signed remotely", func(t *testing.T) {
		_, err := rem.AccountKeys(ctx, uuid.New())
		require.ErrorIs(t, err, signer.ErrNoKey)
	})

	// last: the vault stays locked, unlocking needs the master password
	t.Run("locked vault", func(t *testing.T) {
		socket := os.Getenv("DV_SIGNER_E2E_ADMIN_SOCKET")
		if socket == "" {
			t.Skip("DV_SIGNER_E2E_ADMIN_SOCKET is not set")
		}
		hc := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		}}}
		_, err := signerv1connect.NewAdminServiceClient(hc, "http://dv-signer").Lock(ctx, connect.NewRequest(&signerv1.LockRequest{}))
		require.NoError(t, err)

		// a new transfer is refused on Ready
		err = rem.Ready(ctx, ownerID)
		require.ErrorIs(t, err, signer.ErrLocked)
		require.ErrorIs(t, err, signer.ErrUnavailable)

		// a transfer already in the FSM gets ErrUnavailable from signing and is retried
		to, err := evmAddress(sdk, created, 7)
		require.NoError(t, err)
		_, err = rem.SignEVM(ctx, signer.EVMRequest{
			Context:  signer.Context{OwnerID: ownerID, RequestID: uuid.NewString(), Purpose: signer.PurposeGasTopUp, OwnedDestination: &signer.Derivation{Blockchain: wconstants.BlockchainTypeEthereum, Sequence: 7}},
			Sequence: 0,
			Tx: types.NewTx(&types.DynamicFeeTx{ChainID: big.NewInt(1), Nonce: 9, Gas: 21_000, To: &to, Value: big.NewInt(1),
				GasFeeCap: big.NewInt(30_000_000_000), GasTipCap: big.NewInt(1_000_000_000)}),
		})
		require.ErrorIs(t, err, signer.ErrUnavailable)
		require.NotErrorIs(t, err, signer.ErrPolicyDenied)
	})
}

func accountKey(keys []signer.AccountKey, chain walletsdk.AccountChain, addressType string) walletsdk.AccountKey {
	for _, k := range keys {
		if k.Chain == chain && k.AddressType == addressType {
			return k.AccountKey
		}
	}
	return walletsdk.AccountKey{}
}

func evmAddress(sdk *walletsdk.SDK, keys []signer.AccountKey, sequence uint32) (common.Address, error) {
	a, err := sdk.AddressFromAccount(wconstants.BlockchainTypeEthereum, accountKey(keys, walletsdk.AccountChainEVM, ""), sequence)
	return common.HexToAddress(a), err
}

// btcSweep spends two outputs of one previous transaction, both paid to the hot wallet
// of sequence 3, to the owner's address of sequence to.
func btcSweep(t *testing.T, sdk *walletsdk.SDK, keys []signer.AccountKey, ownerID uuid.UUID, addrType string, to uint32) signer.BitcoinLikeRequest {
	t.Helper()
	key := accountKey(keys, walletsdk.AccountChainBitcoin, addrType)

	scriptOf := func(sequence uint32) []byte {
		a, err := sdk.AddressFromAccount(wconstants.BlockchainTypeBitcoin, key, sequence)
		require.NoError(t, err)
		addr, err := btcutil.DecodeAddress(a, &chaincfg.MainNetParams)
		require.NoError(t, err)
		script, err := txscript.PayToAddrScript(addr)
		require.NoError(t, err)
		return script
	}
	from := scriptOf(3)
	toAddr, err := sdk.AddressFromAccount(wconstants.BlockchainTypeBitcoin, key, to)
	require.NoError(t, err)

	prev := wire.NewMsgTx(2)
	prev.AddTxIn(wire.NewTxIn(wire.NewOutPoint(&chainhash.Hash{1}, 0), nil, nil))
	prev.AddTxOut(wire.NewTxOut(70_000, from))
	prev.AddTxOut(wire.NewTxOut(50_000, from))
	var prevBuf bytes.Buffer
	require.NoError(t, prev.Serialize(&prevBuf))
	prevHash := prev.TxHash()

	tx := wire.NewMsgTx(2)
	var inputs []signer.BitcoinLikeInput
	for i, out := range prev.TxOut {
		tx.AddTxIn(wire.NewTxIn(wire.NewOutPoint(&prevHash, uint32(i)), nil, nil)) //nolint:gosec
		inputs = append(inputs, signer.BitcoinLikeInput{
			Derivation: signer.Derivation{Blockchain: wconstants.BlockchainTypeBitcoin, AddressType: addrType, Sequence: 3},
			Amount:     out.Value,
			PkScript:   out.PkScript,
		})
	}
	tx.AddTxOut(wire.NewTxOut(119_000, scriptOf(to)))
	var buf bytes.Buffer
	require.NoError(t, tx.Serialize(&buf))

	owned := &signer.Derivation{Blockchain: wconstants.BlockchainTypeBitcoin, AddressType: addrType, Sequence: to}
	return signer.BitcoinLikeRequest{
		Context:    signer.Context{OwnerID: ownerID, RequestID: uuid.NewString(), Purpose: signer.PurposeSweep, OwnedDestination: owned},
		Blockchain: wconstants.BlockchainTypeBitcoin,
		UnsignedTx: buf.Bytes(),
		Inputs:     inputs,
		Outputs:    []signer.BitcoinLikeOutput{{Address: toAddr, Owned: owned}},
		FetchPrevTx: func(_ context.Context, txid string) ([]byte, error) {
			if txid != prevHash.String() {
				return nil, errors.New("unknown transaction")
			}
			return prevBuf.Bytes(), nil
		},
	}
}

func tronTransfer(t *testing.T, from, to string) *core.Transaction {
	t.Helper()
	fromAddr, err := address.Base58ToAddress(from)
	require.NoError(t, err)
	toAddr, err := address.Base58ToAddress(to)
	require.NoError(t, err)
	param, err := anypb.New(&core.TransferContract{OwnerAddress: fromAddr.Bytes(), ToAddress: toAddr.Bytes(), Amount: 1_500_000})
	require.NoError(t, err)
	return &core.Transaction{RawData: &core.TransactionRaw{
		RefBlockBytes: []byte{0x01, 0x02},
		RefBlockHash:  []byte{1, 2, 3, 4, 5, 6, 7, 8},
		Expiration:    time.Now().Add(time.Minute).UnixMilli(),
		Timestamp:     time.Now().UnixMilli(),
		FeeLimit:      0,
		Contract:      []*core.Transaction_Contract{{Type: core.Transaction_Contract_TransferContract, Parameter: param}},
	}}
}

// dogePayout pays from the processing wallet (sequence 0, bound by CreateKey) to an
// external address: P2PKH, so dv-signer checks the amount in the previous transaction.
func dogePayout(t *testing.T, sdk *walletsdk.SDK, keys []signer.AccountKey, ownerID uuid.UUID) signer.BitcoinLikeRequest {
	t.Helper()
	key := accountKey(keys, walletsdk.AccountChainDogecoin, "")
	from, err := sdk.AddressFromAccount(wconstants.BlockchainTypeDogecoin, key, 0)
	require.NoError(t, err)
	ext, err := sdk.AddressFromAccount(wconstants.BlockchainTypeDogecoin, key, 9)
	require.NoError(t, err)

	scriptOf := func(a string) []byte {
		addr, err := ltcutil.DecodeAddress(a, sdk.Doge.ChainParams())
		require.NoError(t, err)
		script, err := ltctxscript.PayToAddrScript(addr)
		require.NoError(t, err)
		return script
	}

	prev := wire.NewMsgTx(1)
	prev.AddTxIn(wire.NewTxIn(wire.NewOutPoint(&chainhash.Hash{2}, 0), nil, nil))
	prev.AddTxOut(wire.NewTxOut(500_000_000, scriptOf(from)))
	var prevBuf bytes.Buffer
	require.NoError(t, prev.Serialize(&prevBuf))
	prevHash := prev.TxHash()

	tx := wire.NewMsgTx(1)
	tx.AddTxIn(wire.NewTxIn(wire.NewOutPoint(&prevHash, 0), nil, nil))
	tx.AddTxOut(wire.NewTxOut(400_000_000, scriptOf(ext)))
	var buf bytes.Buffer
	require.NoError(t, tx.Serialize(&buf))

	return signer.BitcoinLikeRequest{
		Context:    signer.Context{OwnerID: ownerID, RequestID: uuid.NewString(), Purpose: signer.PurposePayout},
		Blockchain: wconstants.BlockchainTypeDogecoin,
		UnsignedTx: buf.Bytes(),
		Inputs: []signer.BitcoinLikeInput{{
			Derivation: signer.Derivation{Blockchain: wconstants.BlockchainTypeDogecoin},
			Amount:     500_000_000,
			PkScript:   scriptOf(from),
		}},
		Outputs: []signer.BitcoinLikeOutput{{Address: ext}},
		FetchPrevTx: func(_ context.Context, txid string) ([]byte, error) {
			if txid != prevHash.String() {
				return nil, errors.New("unknown transaction")
			}
			return prevBuf.Bytes(), nil
		},
	}
}
