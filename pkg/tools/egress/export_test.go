package egress

import "net"

// WithResolver is cfg with the resolver its dialer looks hosts up with.
func WithResolver(cfg Config, r *net.Resolver) Config {
	cfg.resolver = r
	return cfg
}
