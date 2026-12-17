package extmeta

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"time"

	"github.com/xJogger/fake-komga-115/internal/netguard"
)

var (
	// ErrSSRFBlocked is returned when a URL or resolved IP points to a non-public or disallowed target.
	ErrSSRFBlocked = netguard.ErrSSRFBlocked
	// ErrInvalidURL is returned when a URL uses an unsupported scheme or lacks a valid host.
	ErrInvalidURL = netguard.ErrInvalidURL
	// ErrInvalidProxyURL is returned when a proxy URL is malformed or uses an unsupported scheme.
	ErrInvalidProxyURL = netguard.ErrInvalidProxyURL
	// ErrTooManyRedirects is returned when HTTP redirects exceed the maximum allowed hops.
	ErrTooManyRedirects = netguard.ErrTooManyRedirects
)

type safeClientOptions struct {
	allowLoopbackForTest bool
	strictFakeIP         *bool
}

// NewSafeHTTPClient builds an *http.Client hardened against SSRF attacks.
func NewSafeHTTPClient(proxyURL string, timeout time.Duration) *http.Client {
	return netguard.NewSafeHTTPClient(proxyURL, timeout)
}

func newSafeHTTPClient(proxyURL string, timeout time.Duration, opts safeClientOptions) *http.Client {
	var ngOpts []netguard.ClientOption
	if opts.allowLoopbackForTest {
		ngOpts = append(ngOpts, netguard.WithAllowLoopbackForTest(true))
	}
	if opts.strictFakeIP != nil {
		ngOpts = append(ngOpts, netguard.WithStrictFakeIP(*opts.strictFakeIP))
	}
	return netguard.NewSafeHTTPClientWithOptions(proxyURL, timeout, ngOpts...)
}

// ValidateExternalURL checks that raw is a public HTTP/HTTPS URL safe against
// literal private/loopback/internal host and non-canonical IPv4 SSRF.
func ValidateExternalURL(raw string) error {
	return netguard.ValidateExternalURL(raw)
}

func validateHTTPURL(raw string) (*url.URL, error) {
	return netguard.ValidateHTTPURL(raw)
}

func makeSafeDialContext(
	dialer netguard.ContextDialer,
	resolver netguard.IPResolver,
	allowLoopback bool,
) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return netguard.MakeSafeDialContext(dialer, resolver, allowLoopback)
}

func isPublicAddr(addr netip.Addr, allowLoopback bool) bool {
	return netguard.IsPublicAddr(addr, allowLoopback)
}
