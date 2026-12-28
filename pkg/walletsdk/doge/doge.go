package doge

import (
	"context"
	"fmt"

	"github.com/dv-net/dv-processing/pkg/walletsdk/noderpc"
)

type Config struct {
	RPCConfig noderpc.Config
}

type Doge struct {
	node      *noderpc.Client
	WalletSDK *WalletSDK
}

func NewDoge(conf Config, walletSDK *WalletSDK) (*Doge, error) {
	node, err := noderpc.New(conf.RPCConfig)
	if err != nil {
		return nil, fmt.Errorf("init Dogecoin connection with node: %w", err)
	}

	return &Doge{
		node:      node,
		WalletSDK: walletSDK,
	}, nil
}

// Name returns the service name
func (d *Doge) Name() string { return "doge-service" }

// Node returns the RPC client
func (d *Doge) Node() *noderpc.Client { return d.node }

// Start
func (d *Doge) Start(_ context.Context) error {
	return nil
}

// Stop
func (d *Doge) Stop(_ context.Context) error {
	return nil
}
