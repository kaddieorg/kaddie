package egress

import (
	"net"
	"net/netip"
	"slices"
	"testing"
)

// WithResolver is cfg with the resolver its dialer looks hosts up with.
func WithResolver(cfg Config, r *net.Resolver) Config {
	cfg.resolver = r
	return cfg
}

// AlsoRefuse makes every client refuse addr until the test ends, as it
// refuses a metadata address.
func AlsoRefuse(t *testing.T, addr string) {
	old := metadata
	metadata = append(slices.Clone(metadata), netip.MustParseAddr(addr))
	t.Cleanup(func() { metadata = old })
}
