package main

import (
	"context"
	"fmt"

	"github.com/dv-net/dv-processing/internal/blockchains"
	"github.com/dv-net/dv-processing/internal/config"
	"github.com/dv-net/dv-processing/internal/constants"
	"github.com/dv-net/dv-processing/internal/dispatcher"
	"github.com/dv-net/dv-processing/internal/eproxy"
	"github.com/dv-net/dv-processing/internal/fsm/signctx"
	"github.com/dv-net/dv-processing/internal/services/baseservices"
	"github.com/dv-net/dv-processing/internal/services/system"
	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/store"
	"github.com/dv-net/dv-processing/pkg/postgres"
	"github.com/dv-net/dv-processing/pkg/walletsdk"
	"github.com/dv-net/dv-processing/pkg/walletsdk/tron"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	"github.com/dv-net/mx/logger"
	"github.com/fbsobreira/gotron-sdk/pkg/common"
	"github.com/fbsobreira/gotron-sdk/pkg/proto/core"
	"github.com/google/uuid"
	"github.com/urfave/cli/v3"
)

func blockchainCMD() *cli.Command {
	return &cli.Command{
		Name:  "blockchain",
		Usage: "blockchain tools",
		Commands: []*cli.Command{
			tronCMD(),
		},
	}
}

func tronCMD() *cli.Command {
	return &cli.Command{
		Name:  "tron",
		Usage: "tron tools",
		Commands: []*cli.Command{
			tronReclaimResourceCMD(),
		},
	}
}

func tronReclaimResourceCMD() *cli.Command {
	return &cli.Command{
		Name:  "reclaim-resource",
		Usage: "reclaim resource",
		Flags: []cli.Flag{
			cfgPathsFlag(),
			&cli.StringFlag{
				Name:     "processing-address",
				Aliases:  []string{"pa"},
				Required: true,
				Usage:    "processing wallet address",
			},
			&cli.StringFlag{
				Name:     "destination-address",
				Aliases:  []string{"da"},
				Required: true,
				Usage:    "destination address",
			},
			&cli.StringFlag{
				Name:     "type",
				Required: true,
				Usage:    "resource type (bandwidth or energy)",
			},
		},
		Action: func(ctx context.Context, cl *cli.Command) error {
			conf, err := config.Load[config.Config](cl.StringSlice("configs"), envPrefix)
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}

			loggerOpts := append(defaultLoggerOpts(), logger.WithConfig(conf.Log))

			l := logger.NewExtended(loggerOpts...)
			defer func() {
				_ = l.Sync()
			}()

			if !conf.Blockchain.Tron.Enabled {
				return fmt.Errorf("tron is disabled")
			}

			// init postgres connection
			psql, err := postgres.New(ctx, conf.Postgres, l)
			if err != nil {
				return fmt.Errorf("failed to init postgres: %w", err)
			}

			// init store
			st := store.New(psql)

			// init system service
			systemSvc := system.New(l, st, version, commitHash)
			pID, err := systemSvc.ProcessingID(ctx)
			if err != nil {
				return fmt.Errorf("processing ID: %w", err)
			}

			appCtx := context.WithValue(ctx, constants.ProcessingIDParamName, pID)
			appCtx = context.WithValue(appCtx, constants.ProcessingVersionParamName, systemSvc.SystemVersion(ctx))

			// init wallet sdk
			sdk := walletsdk.New(walletsdk.Config{TON: walletsdk.TonConfig{Network: conf.Blockchain.TON.Network}})

			// init explorer proxy service
			explorerProxySvc, err := eproxy.New(appCtx, conf.ExplorerProxy, sdk.TON)
			if err != nil {
				return fmt.Errorf("failed to init eproxy service: %w", err)
			}

			identity, err := constants.IdentityFromContext(appCtx)
			if err != nil {
				return fmt.Errorf("get processing identity: %w", err)
			}

			// init tron service and make it unnecessary if tron is disabled
			tronService, err := tron.NewTron(conf.Blockchain.Tron.ConvertToSDKConfig(identity))
			if err != nil {
				return fmt.Errorf("failed to init tron service: %w", err)
			}

			if err := tronService.Start(appCtx); err != nil {
				return fmt.Errorf("failed to start tron service: %w", err)
			}

			defer func() {
				_ = tronService.Stop(appCtx)
			}()

			bc, err := blockchains.New(appCtx, conf.Blockchain, sdk)
			if err != nil {
				return fmt.Errorf("failed to init blockchains: %w", err)
			}

			// init base services
			dsptch := dispatcher.New()
			baseSvc, err := baseservices.New(appCtx, l, conf, st, explorerProxySvc, bc, systemSvc, dsptch, nil, sdk)
			if err != nil {
				return fmt.Errorf("failed to init base services: %w", err)
			}

			// get processing wallet
			processingWallet, err := baseSvc.Wallets().Processing().Get(appCtx, wconstants.BlockchainTypeTron, cl.String("processing-address"))
			if err != nil {
				return fmt.Errorf("get processing wallet: %w", err)
			}

			var resourceType core.ResourceCode
			switch cl.String("type") {
			case "bandwidth":
				resourceType = core.ResourceCode_BANDWIDTH
			case "energy":
				resourceType = core.ResourceCode_ENERGY
			default:
				return fmt.Errorf("invalid resource type %s", cl.String("type"))
			}

			destination := cl.String("destination-address")

			// the destination is normally the owner's hot wallet the resources were delegated to
			ownedDestination, _, err := signctx.Owned(appCtx, baseSvc.Wallets(), processingWallet.OwnerID, wconstants.BlockchainTypeTron, destination)
			if err != nil {
				return fmt.Errorf("check destination: %w", err)
			}

			sctx := signer.Context{
				OwnerID:          processingWallet.OwnerID,
				RequestID:        "cli-reclaim-" + uuid.NewString(),
				Purpose:          signer.PurposeResourceReclaim,
				OwnedDestination: ownedDestination,
			}

			reclaimResourceParams := tron.ReclaimResourceParams{
				FromAddress:  processingWallet.Address,
				ToAddress:    destination,
				ResourceType: resourceType,
				Sign: func(ctx context.Context, tx *core.Transaction) (*core.Transaction, error) {
					signed, err := baseSvc.Signer().SignTron(ctx, signer.TronRequest{
						Context:  sctx,
						From:     processingWallet.Address,
						Sequence: uint32(processingWallet.Sequence), //nolint:gosec
						Tx:       tx,
					})
					if err != nil {
						return nil, err
					}

					if err := signer.CheckSignedTron(tx, signed, processingWallet.Address); err != nil {
						return nil, err
					}

					return signed, nil
				},
			}

			l.Infow(
				"reclaim resource",
				"from", reclaimResourceParams.FromAddress,
				"to", reclaimResourceParams.ToAddress,
				"resource", cl.String("type"),
			)

			tx, err := tronService.ReclaimResource(appCtx, reclaimResourceParams)
			if err != nil {
				return fmt.Errorf("reclaim resource: %w", err)
			}

			l.Infof("tx hash: %s", common.Bytes2Hex(tx.Txid))

			return nil
		},
	}
}
