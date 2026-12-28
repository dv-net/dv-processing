package btc

import (
	"context"
	"fmt"

	"github.com/dv-net/dv-processing/pkg/walletsdk/noderpc"
)

type Config struct {
	RPCConfig noderpc.Config
}

type BTC struct {
	node      *noderpc.Client
	WalletSDK *WalletSDK
}

func NewBTC(conf Config, walletSDK *WalletSDK) (*BTC, error) {
	node, err := noderpc.New(conf.RPCConfig)
	if err != nil {
		return nil, fmt.Errorf("init btc connection with node: %w", err)
	}

	return &BTC{
		node:      node,
		WalletSDK: walletSDK,
	}, nil
}

// Name returns the service name
func (t *BTC) Name() string { return "btc-service" }

// Node returns the RPC client
func (t *BTC) Node() *noderpc.Client { return t.node }

// Start
func (t *BTC) Start(_ context.Context) error {
	return nil
}

// Stop
func (t *BTC) Stop(_ context.Context) error {
	return nil
}
