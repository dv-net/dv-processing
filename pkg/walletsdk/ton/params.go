package ton

// ChainParams are the TON network settings that affect wallet addresses.
type ChainParams struct {
	Name     string
	GlobalID int32
	TestOnly bool
}

var (
	MainNetParams = ChainParams{Name: "mainnet", GlobalID: -239}
	TestNetParams = ChainParams{Name: "testnet", GlobalID: -3, TestOnly: true}
)
