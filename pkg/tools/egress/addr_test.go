package egress

import (
	"net/http"
	"net/netip"
	"net/url"
	"testing"
)

// The address rule on its own, for addresses a test can't dial: metadata,
// IPv6 link-local and fd00:ec2::254 among them.
func TestTT13_AddressRule(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1":              true,
		"127.10.0.1":             true,
		"::1":                    true,
		"::ffff:127.0.0.1":       true,
		"0.0.0.0":                true,
		"::":                     true,
		"169.254.169.254":        true,
		"169.254.1.1":            true,
		"::ffff:169.254.169.254": true,
		"fe80::1":                true,
		"fe80::1%eth0":           true,
		"fd00:ec2::254":          true,
		"fd20:ce::254":           true,
		"fd00:c1::a9fe:a9fe":     true,
		"64:ff9b::a9fe:a9fe":     true,
		"64:ff9b::a9fe:a9fd":     false,
		"ff02::1":                true,
		"10.0.0.1":               false,
		"172.16.5.4":             false,
		"192.168.1.1":            false,
		"fd00:ec2::253":          false,
		"8.8.8.8":                false,
		"2001:db8::1":            false,
	} {
		if got := refused(netip.MustParseAddr(addr), false); got != want {
			t.Errorf("%s: refused = %v, want %v", addr, got, want)
		}
	}
	if refused(netip.MustParseAddr("127.0.0.1"), true) {
		t.Error("AllowLoopback still refuses loopback")
	}
	if !refused(netip.MustParseAddr("169.254.169.254"), true) {
		t.Error("AllowLoopback lets the metadata address through")
	}
}

func TestTT13_DialCheckRefusesWhatTheRuleRefuses(t *testing.T) {
	if err := checkDial("169.254.169.254:80", false); err == nil {
		t.Error("the metadata address was allowed")
	}
	if err := checkDial("[fd00:ec2::254]:80", false); err == nil {
		t.Error("the IPv6 metadata address was allowed")
	}
	if err := checkDial("10.1.2.3:443", false); err != nil {
		t.Errorf("a private address was refused: %v", err)
	}
}

// net/http reads the proxy environment once per process, so the behaviour
// test of TT14 can't catch a regression once another test has made a
// request. This pins the transport's setting itself.
func TestTT14_TransportHasNoProxy(t *testing.T) {
	c, err := New(Config{URL: &url.URL{Scheme: "https", Host: "a.example"}})
	if err != nil {
		t.Fatal(err)
	}
	if c.client.Transport.(*http.Transport).Proxy != nil {
		t.Error("the transport takes a proxy")
	}
}
