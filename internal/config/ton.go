package config

import (
	"errors"
	"net/http"
	"net/url"

	"github.com/dv-net/dv-processing/internal/constants"
	"github.com/dv-net/dv-processing/pkg/walletsdk/ton"
)

// TONNode is a TON HTTP API v2 (ton-http-api). Transfers are sent and followed through it.
type TONNode struct {
	Address string `json:"address" yaml:"address" default:"https://node-ton.dv.net" usage:"url of TON HTTP API v2" example:"https://node-ton.dv.net"`
}

// TONBlockchain holds TON settings.
//
// Wallets are created only when it is enabled: every address is derived by dv-signer, which
// must have "ton" in networks.enabled and the same network (networks.testnet).
// Enabled turns on deposit scanning through eproxy and transfers.
type TONBlockchain struct {
	Enabled                 bool   `json:"enabled" default:"true"`
	Network                 string `yaml:"network" json:"network" validate:"required,oneof=mainnet testnet" default:"mainnet" example:"mainnet / testnet" usage:"network used to encode wallet addresses"`
	BackfillThresholdBlocks int64  `yaml:"backfill_threshold_blocks" json:"backfill_threshold_blocks" default:"0"`
	Node                    TONNode
}

func (s TONBlockchain) Validate() error {
	if !s.Enabled {
		return nil
	}
	u, err := url.Parse(s.Node.Address)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("ton: node address must be an http(s) url of TON HTTP API v2")
	}
	return nil
}

func (s TONBlockchain) ConvertToSDKConfig(identity constants.ProcessingIdentity) ton.NodeConfig {
	headers := http.Header{}
	headers.Set(constants.ProcessingIDParamName.String(), identity.ID)
	headers.Set(constants.ProcessingVersionParamName.String(), identity.Version)
	return ton.NodeConfig{Address: s.Node.Address, Headers: headers}
}
