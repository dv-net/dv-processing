package ltc

import (
	"context"
	"fmt"

	"github.com/dv-net/dv-processing/pkg/walletsdk/noderpc"
)

type Config struct {
	RPCConfig noderpc.Config
}

type LTC struct {
	node      *noderpc.Client
	WalletSDK *WalletSDK
}

func NewLTC(conf Config, walletSDK *WalletSDK) (*LTC, error) {
	node, err := noderpc.New(conf.RPCConfig)
	if err != nil {
		return nil, fmt.Errorf("init litecoin connection with node: %w", err)
	}

	return &LTC{
		node:      node,
		WalletSDK: walletSDK,
	}, nil
}

// Name returns the service name
func (t *LTC) Name() string { return "ltc-service" }

// Node returns the RPC client
func (t *LTC) Node() *noderpc.Client { return t.node }

// Start
func (t *LTC) Start(_ context.Context) error {
	return nil
}

// Stop
func (t *LTC) Stop(_ context.Context) error {
	return nil
}
