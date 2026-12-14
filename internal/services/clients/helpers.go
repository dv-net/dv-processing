package clients

import (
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
