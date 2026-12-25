package ton

// ValidateAddress reports whether address is a well-formed TON address in the basechain or masterchain.
// It accepts user-friendly (EQ…/UQ…) and raw (0:<hex>) forms and does not check the network flag.
func ValidateAddress(address string) bool {
	_, ok := parseValid(address)
	return ok
}

// ValidateAddress additionally rejects user-friendly addresses whose test-only flag
// does not match the SDK network.
func (s *WalletSDK) ValidateAddress(address string) bool {
	addr, ok := parseValid(address)
	if !ok {
		return false
	}
	isFriendly := len(address) == friendlyAddressLen
	return !isFriendly || addr.TestOnly == s.chainParams.TestOnly
}

func parseValid(address string) (Address, bool) {
	addr, err := ParseAddress(address)
	if err != nil {
		return Address{}, false
	}
	return addr, addr.Workchain == 0 || addr.Workchain == -1
}

// NormalizeAddress converts any address form (raw "0:<hex>", EQ…, UQ…, kQ…, 0Q…) into the form
// wallets are stored in: user-friendly, non-bounceable, with the test-only flag of the SDK network.
// eproxy returns raw addresses, so they must be normalized before matching against stored wallets.
func (s *WalletSDK) NormalizeAddress(address string) (string, error) {
	addr, ok := parseValid(address)
	if !ok {
		return "", ErrInvalidAddress
	}
	addr.Bounceable = false
	addr.TestOnly = s.chainParams.TestOnly
	return addr.String(), nil
}
