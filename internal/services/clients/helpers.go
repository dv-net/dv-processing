package clients

import (
	"context"
	"net"
	"net/url"
	"slices"
)

func validateCallbackURL(callbackURL string) bool {
	if callbackURL == "" {
		return false
	}

	url, err := url.Parse(callbackURL)
	if err != nil {
		return false
	}

	if !slices.Contains([]string{"http", "https"}, url.Scheme) {
		return false
	}

	if url.Host == "" {
		return false
	}

	return true
}

func validateDomain(ctx context.Context, domain string) bool { //nolint:unused
	dom, err := url.Parse(domain)
	if err != nil {
		return false
	}
	addrs, err := net.DefaultResolver.LookupHost(ctx, dom.Host)
	if err != nil {
		return false
	}
	if len(addrs) == 0 {
		return false
	}
	return true
}
