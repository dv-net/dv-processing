package config

import "fmt"

// btcLikeNoAuthPass is sent as the RPC password when the node is configured
// without credentials: Traefik in front of our nodes replaces it with the real one,
// nodes that do not check auth ignore it.
const btcLikeNoAuthPass = "none"

// validateBTCLikeNodeAuth allows the node to be used without credentials,
// but if a login is provided the password must be provided too.
func validateBTCLikeNodeAuth(chain, login, secret string) error {
	if login != "" && secret == "" {
		return fmt.Errorf("%s: node password must not be empty when node login is set", chain)
	}
	return nil
}

// btcLikeRPCAuth returns the user/pass pair of a btc-like node.
func btcLikeRPCAuth(login, secret string) (string, string) {
	if secret == "" {
		return login, btcLikeNoAuthPass
	}
	return login, secret
}
