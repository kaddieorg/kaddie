// Package egress is the only HTTP client in kaddie-tools (kaddie-tools tab
// §10.1, decision D16). With no egress NetworkPolicy (D5), its rules are the
// only thing keeping a source's traffic on the source's destination, so every
// source type sends through a Client and nothing else builds an HTTP client
// or transport: a forbidigo rule in .golangci.yml rejects one anywhere under
// pkg/tools or cmd/kaddie-tools outside this package.
//
// A Client is pinned to one origin, the scheme, host and port of its source's
// url:
//   - Do refuses a request to any other origin with Destination.
//   - A redirect is followed only to the same origin, at most 3 times; any
//     other fails with RedirectRefused.
//   - Every connection's resolved address is checked when the socket is
//     opened, so a DNS answer that changes between lookup and connect is
//     caught: loopback, unspecified, link-local and cloud metadata addresses
//     fail with Destination. Private ranges are allowed. Each refused
//     address goes to OnRefused once, also when the dial moves on to another
//     address.
//   - http:// is accepted only for in-cluster Service hosts.
//   - HTTP_PROXY, HTTPS_PROXY and NO_PROXY are ignored.
//   - TLS 1.2 is the minimum, certificates are always verified against the
//     system roots plus the source's CA, and the client certificate is asked
//     for at each handshake, so a rotated one is used without a restart.
//
// Do returns an *api.Error for Destination and RedirectRefused. Any other
// failure (a refused connection, a TLS error, the caller's context ending)
// comes back as the transport's error, for the source type to map; context
// errors still match errors.Is.
package egress

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/config"
)

// MaxRedirects is how many same-origin redirects one request may follow.
const MaxRedirects = 3

const (
	dialTimeout      = 10 * time.Second
	handshakeTimeout = 10 * time.Second
	idleConnTimeout  = 90 * time.Second

	// maxErrorBody is how much of a non-2xx body an HTTPClient lets through:
	// go-git reads such a body into memory whole.
	maxErrorBody = 64 << 10
)

type Config struct {
	// URL is the source's url: its origin is the only destination.
	URL           *url.URL
	ClusterDomain string
	// CA is a PEM bundle trusted on top of the system roots; nil for none.
	CA []byte
	// ClientCert, when set, supplies the mTLS certificate at each handshake.
	ClientCert func() (*tls.Certificate, error)
	// OnRefused is told of each address refused at dial time, once, with
	// the request's context: also when the dial goes on to another address,
	// whatever the request ends with. returned says Do returns this refusal
	// as its Destination error. It logs and counts the refusal.
	OnRefused func(ctx context.Context, addr string, returned bool)
	// AllowLoopback lets loopback addresses and http:// to a loopback host
	// through. TESTS ONLY: a forbidigo rule bans it outside _test.go files.
	AllowLoopback bool

	// resolver looks hosts up; nil is the system's. Tests set it.
	resolver *net.Resolver
}

// ErrCAInvalid: Config.CA holds no PEM certificate.
var ErrCAInvalid = errors.New("the CA bundle holds no PEM certificate")

type Client struct {
	origin    origin
	client    *http.Client
	onRefused func(context.Context, string, bool)
}

type origin struct{ scheme, host string }

func originOf(u *url.URL) origin {
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[scheme]
	}
	return origin{scheme: scheme, host: net.JoinHostPort(host, port)}
}

func (o origin) String() string { return o.scheme + "://" + o.host }

func New(cfg Config) (*Client, error) {
	if cfg.URL == nil || cfg.URL.Hostname() == "" {
		return nil, errors.New("egress: the source URL has no host")
	}
	switch cfg.URL.Scheme {
	case "https":
	case "http":
		host := cfg.URL.Hostname()
		if !config.InCluster(host, cfg.ClusterDomain) && (!cfg.AllowLoopback || !isLoopbackHost(host)) {
			return nil, fmt.Errorf("egress: http:// is allowed only for hosts ending in .svc or .svc.%s, not %s", cfg.ClusterDomain, cfg.URL.Hostname())
		}
	default:
		return nil, fmt.Errorf("egress: scheme %q is not http or https", cfg.URL.Scheme)
	}
	roots, err := x509.SystemCertPool()
	if err != nil {
		roots = x509.NewCertPool()
	}
	if cfg.CA != nil && !roots.AppendCertsFromPEM(cfg.CA) {
		return nil, ErrCAInvalid
	}
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}
	if cfg.ClientCert != nil {
		tlsCfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return cfg.ClientCert() }
	}
	c := &Client{origin: originOf(cfg.URL), onRefused: cfg.OnRefused}
	dialer := &net.Dialer{
		Timeout:  dialTimeout,
		Resolver: cfg.resolver,
		ControlContext: func(ctx context.Context, _, address string, _ syscall.RawConn) error {
			err := checkDial(address, cfg.AllowLoopback)
			if err != nil {
				c.refused(ctx, err.addr)
				return err
			}
			return nil
		},
	}
	transport := &http.Transport{
		Proxy:               nil,
		DialContext:         dialer.DialContext,
		TLSClientConfig:     tlsCfg,
		TLSHandshakeTimeout: handshakeTimeout,
		IdleConnTimeout:     idleConnTimeout,
		ForceAttemptHTTP2:   true,
	}
	c.client = &http.Client{Transport: transport, CheckRedirect: c.checkRedirect}
	return c, nil
}

// CloseIdleConnections drops pooled connections, so the next request
// handshakes again with the current client certificate.
func (c *Client) CloseIdleConnections() { c.client.CloseIdleConnections() }

// Do sends req, which must be on the client's origin, and follows
// same-origin redirects.
func (c *Client) Do(req *http.Request) (*http.Response, error) {
	if o := originOf(req.URL); o != c.origin {
		return nil, api.NewError(api.ReasonDestination, "the request is not for the source's origin")
	}
	tally := &refusals{report: func(addr string, returned bool) {
		if c.onRefused != nil {
			c.onRefused(req.Context(), addr, returned)
		}
	}}
	resp, err := c.client.Do(req.WithContext(context.WithValue(req.Context(), refusalsKey{}, tally))) //nolint:gosec // G704: the origin is checked above, redirects by checkRedirect and every address at dial time.
	var refused *refusedError
	if errors.As(err, &refused) {
		tally.finish(refused.addr)
		return nil, api.NewError(api.ReasonDestination, "the source's address is one kaddie-tools never connects to")
	}
	tally.finish("")
	if err == nil {
		return resp, nil
	}
	if errors.Is(err, errRedirect) {
		return nil, api.NewError(api.ReasonRedirectRefused, fmt.Sprintf("the source redirected to another origin or more than %d times", MaxRedirects))
	}
	return nil, err
}

// HTTPClient is c for a library that takes an *http.Client. Every request goes
// through Do. A response body fails with ResponseTooLarge once more than
// maxBodyBytes of it are read, and a non-2xx one after 64 KiB at the latest.
//
// Do's errors come back inside a *url.Error, so errors.As finds them.
func (c *Client) HTTPClient(maxBodyBytes int64) *http.Client {
	return &http.Client{Transport: roundTripper{client: c, maxBody: maxBodyBytes}}
}

type roundTripper struct {
	client  *Client
	maxBody int64
}

func (t roundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.client.Do(req)
	if err != nil {
		return nil, err
	}
	limit := t.maxBody
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		limit = min(limit, maxErrorBody)
	}
	resp.Body = &limitedBody{ReadCloser: resp.Body, limit: limit, left: limit}
	return resp, nil
}

type limitedBody struct {
	io.ReadCloser
	limit, left int64
}

func (b *limitedBody) Read(p []byte) (int, error) {
	if int64(len(p)) > b.left+1 {
		p = p[:b.left+1]
	}
	n, err := b.ReadCloser.Read(p)
	if int64(n) > b.left {
		n = int(b.left)
		err = api.NewError(api.ReasonResponseTooLarge, fmt.Sprintf("the source's response is over the %d byte limit", b.limit))
	}
	b.left -= int64(n)
	return n, err
}

var errRedirect = errors.New("redirect refused")

func (c *Client) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > MaxRedirects || originOf(req.URL) != c.origin {
		return errRedirect
	}
	return nil
}

type refusedError struct{ addr string }

func (e *refusedError) Error() string { return "refused destination " + e.addr }

type refusalsKey struct{}

// refusals collects the dial-time refusals of one Do until it ends, then
// reports each once; one that comes later is reported as it happens.
type refusals struct {
	report func(addr string, returned bool)
	mu     sync.Mutex
	addrs  []string
	done   bool
}

func (r *refusals) add(addr string) {
	r.mu.Lock()
	if !r.done {
		r.addrs = append(r.addrs, addr)
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()
	r.report(addr, false)
}

// finish reports the refusals so far: returned, if not empty, is the one Do
// returns.
func (r *refusals) finish(returned string) {
	r.mu.Lock()
	addrs := r.addrs
	r.done = true
	r.mu.Unlock()
	for _, a := range addrs {
		r.report(a, a == returned)
		if a == returned {
			returned = ""
		}
	}
	if returned != "" {
		r.report(returned, true)
	}
}

// refused reports a refusal to the Do whose dial it is, or straight away.
func (c *Client) refused(ctx context.Context, addr string) {
	if t, ok := ctx.Value(refusalsKey{}).(*refusals); ok {
		t.add(addr)
	} else if c.onRefused != nil {
		c.onRefused(ctx, addr, false)
	}
}

func checkDial(address string, allowLoopback bool) *refusedError {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return &refusedError{addr: address}
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || refused(ip, allowLoopback) {
		return &refusedError{addr: address}
	}
	return nil
}

// metadata are the cloud metadata servers' addresses that aren't link-local.
var metadata = []netip.Addr{
	netip.MustParseAddr("169.254.169.254"),
	netip.MustParseAddr("fd00:ec2::254"),      // AWS
	netip.MustParseAddr("fd20:ce::254"),       // GCE
	netip.MustParseAddr("fd00:c1::a9fe:a9fe"), // OCI
	netip.MustParseAddr("64:ff9b::a9fe:a9fe"), // 169.254.169.254 through NAT64
}

// refused is §10.1's address rule: loopback, unspecified, link-local and
// cloud metadata addresses are never dialled.
func refused(ip netip.Addr, allowLoopback bool) bool {
	ip = ip.Unmap().WithZone("")
	for _, m := range metadata {
		if ip == m {
			return true
		}
	}
	switch {
	case ip.IsLoopback():
		return !allowLoopback
	case ip.IsUnspecified(), ip.IsLinkLocalUnicast(), ip.IsLinkLocalMulticast(), ip.IsInterfaceLocalMulticast():
		return true
	}
	return false
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

// ReadLimited reads resp's body; the caller closes it. A body over max bytes
// fails with ResponseTooLarge: a cut-off document can't be shaped (§10.3).
func ReadLimited(resp *http.Response, max int) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(resp.Body, int64(max)+1))
	if err != nil {
		return nil, err
	}
	if len(b) > max {
		return nil, api.NewError(api.ReasonResponseTooLarge, fmt.Sprintf("the source's response is over the %d byte limit (maxResponseBytes)", max))
	}
	return b, nil
}
