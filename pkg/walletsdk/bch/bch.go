package bch

import (
	"context"
	"fmt"

	"github.com/dv-net/dv-processing/pkg/walletsdk/noderpc"
)

type Config struct {
	RPCConfig noderpc.Config
}

type BCH struct {
	node      *noderpc.Client
	WalletSDK *WalletSDK
}

func NewBCH(conf Config, walletSDK *WalletSDK) (*BCH, error) {
	node, err := noderpc.New(conf.RPCConfig)
	if err != nil {
		return nil, fmt.Errorf("init bch connection with node: %w", err)
	}

	return &BCH{
		node:      node,
		WalletSDK: walletSDK,
	}, nil
}

// Name returns the service name
func (t *BCH) Name() string { return "bch-service" }

// Node returns the RPC client
func (t *BCH) Node() *noderpc.Client { return t.node }

// Start
func (t *BCH) Start(_ context.Context) error {
	return nil
}

// Stop
func (t *BCH) Stop(_ context.Context) error {
	return nil
}
