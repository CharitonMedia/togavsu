package marketplace

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// ErrOutsideHostRefused means a test helper was pointed at a non-local host.
var ErrOutsideHostRefused = errors.New("marketplace: test helpers refuse any host that is not local")

// RequireLocalBaseURL refuses any base URL that is not a local test server.
// Test helpers that dial must call this (MKT-07).
func RequireLocalBaseURL(base string) error {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ErrOutsideHostRefused
	}
	host := u.Hostname()
	switch host {
	case "127.0.0.1", "localhost", "::1":
		return nil
	default:
		if strings.HasSuffix(host, ".localhost") {
			return nil
		}
		return ErrOutsideHostRefused
	}
}

// Check every round trip, including redirects, before the underlying transport dials.
type localTestTransport struct{ base http.RoundTripper }

func (t localTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := RequireLocalBaseURL(r.URL.String()); err != nil {
		return nil, err
	}
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(r)
}
