package config

// TONBlockchain holds TON settings.
//
// Addresses are generated regardless of Enabled: processing wallets are created for every blockchain.
// Enabled turns on deposit scanning through eproxy. Withdrawals are not supported yet.
type TONBlockchain struct {
	Enabled                 bool   `json:"enabled" default:"true"`
	Network                 string `yaml:"network" json:"network" validate:"required,oneof=mainnet testnet" default:"mainnet" example:"mainnet / testnet" usage:"network used to encode wallet addresses"`
	BackfillThresholdBlocks int64  `yaml:"backfill_threshold_blocks" json:"backfill_threshold_blocks" default:"0"`
}
