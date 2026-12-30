package app

import (
	"errors"
	"fmt"
	"net/url"
	"os"

	"sigs.k8s.io/yaml"
)

// ErrBadConfig wraps every startup error caused by flags or config.yaml, so
// the command can exit with the bad-config code.
var ErrBadConfig = errors.New("bad configuration")

// Config is /etc/kaddie-ui/config.yaml, which the chart renders from ui.*.
// It is parsed and validated once at startup; unknown keys are refused.
type Config struct {
	OIDC struct {
		Issuer   string   `json:"issuer"`
		ClientID string   `json:"clientID"`
		Scopes   []string `json:"scopes"`
		// ClientSecretFile is optional: only a confidential client has one.
		// ClientSecretName is the Secret the chart mounts it from; it only
		// appears in the startup check's message (decision 14).
		ClientSecretFile string `json:"clientSecretFile"`
		ClientSecretName string `json:"clientSecretName"`
		// CAFile is an extra CA bundle for an issuer with a private CA.
		CAFile string `json:"caFile"`
	} `json:"oidc"`
	// SessionsURL is the kaddie-sessions API, reached over TLS verified
	// against CAFile with the projected token in SessionsTokenFile.
	SessionsURL       string `json:"sessionsURL"`
	CAFile            string `json:"caFile"`
	SessionsTokenFile string `json:"sessionsTokenFile"`
	// ToolsURL is the kaddie-tools API, reached the same way with the
	// projected token in ToolsTokenFile.
	ToolsURL       string `json:"toolsURL"`
	ToolsTokenFile string `json:"toolsTokenFile"`
	// TLS is the serving key pair, kaddie-ui-tls. Both empty serves plain
	// HTTP, for an ingress that terminates TLS (ui.tls.terminateAt ingress).
	TLS struct {
		CertFile string `json:"certFile"`
		KeyFile  string `json:"keyFile"`
	} `json:"tls"`
	InboxRefreshSeconds   int  `json:"inboxRefreshSeconds"`
	RecurrenceThreshold   int  `json:"recurrenceThreshold"`
	MaxConcurrentPreviews int  `json:"maxConcurrentPreviews"`
	ClientErrorReporting  bool `json:"clientErrorReporting"`
	Proposals             struct {
		ExpirySeconds int64 `json:"expirySeconds"`
	} `json:"proposals"`
	Listen        string `json:"listen"`
	MetricsListen string `json:"metricsListen"`
}

func defaultConfig() *Config {
	c := &Config{ //nolint:gosec // G101: the *File fields are paths of mounted secrets, not credentials.
		CAFile:                "/var/run/secrets/kaddie/ca/ca.crt",
		SessionsTokenFile:     "/var/run/secrets/kaddie/tokens/kaddie-sessions",
		ToolsTokenFile:        "/var/run/secrets/kaddie/tools-token/kaddie-tools",
		InboxRefreshSeconds:   30,
		RecurrenceThreshold:   2,
		MaxConcurrentPreviews: 8,
		Listen:                ":8443",
		MetricsListen:         ":9090",
	}
	c.TLS.CertFile = "/var/run/secrets/kaddie/tls/tls.crt"
	c.TLS.KeyFile = "/var/run/secrets/kaddie/tls/tls.key"
	c.OIDC.Scopes = []string{"openid", "profile", "email"}
	c.OIDC.ClientSecretName = "kaddie-ui-oidc"
	return c
}

type configError struct{ key, problem string }

func (e *configError) Error() string { return fmt.Sprintf("config key %s: %s", e.key, e.problem) }

func (e *configError) Unwrap() error { return ErrBadConfig }

func bad(key, format string, args ...any) error {
	return &configError{key: key, problem: fmt.Sprintf(format, args...)}
}

// LoadConfig reads, defaults and validates config.yaml.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: the path is the --config flag, set by the operator.
	if err != nil {
		return nil, fmt.Errorf("%w: config: %w (the chart renders it from ui.* into the ConfigMap kaddie-ui)", ErrBadConfig, err)
	}
	c := defaultConfig()
	if err := yaml.UnmarshalStrict(data, c); err != nil {
		return nil, fmt.Errorf("%w: config %s: %w", ErrBadConfig, path, err)
	}
	return c, c.validate()
}

func (c *Config) validate() error {
	switch {
	case c.OIDC.Issuer == "":
		return bad("oidc.issuer", "is required (ui.oidc.issuer)")
	case absoluteURL(c.OIDC.Issuer) != nil:
		return bad("oidc.issuer", "%v", absoluteURL(c.OIDC.Issuer))
	case c.OIDC.ClientID == "":
		return bad("oidc.clientID", "is required (ui.oidc.clientID)")
	case len(c.OIDC.Scopes) == 0:
		return bad("oidc.scopes", "must not be empty")
	case c.SessionsURL == "":
		return bad("sessionsURL", "is required")
	case absoluteURL(c.SessionsURL) != nil:
		return bad("sessionsURL", "%v", absoluteURL(c.SessionsURL))
	case c.CAFile == "":
		return bad("caFile", "must not be empty")
	case c.SessionsTokenFile == "":
		return bad("sessionsTokenFile", "must not be empty")
	case c.ToolsURL == "":
		return bad("toolsURL", "is required")
	case absoluteURL(c.ToolsURL) != nil:
		return bad("toolsURL", "%v", absoluteURL(c.ToolsURL))
	case c.ToolsTokenFile == "":
		return bad("toolsTokenFile", "must not be empty")
	case (c.TLS.CertFile == "") != (c.TLS.KeyFile == ""):
		return bad("tls", "certFile and keyFile must be set together, or both empty for plain HTTP")
	case c.InboxRefreshSeconds < 1:
		return bad("inboxRefreshSeconds", "must be at least 1, got %d", c.InboxRefreshSeconds)
	case c.RecurrenceThreshold < 0:
		return bad("recurrenceThreshold", "must not be negative, got %d", c.RecurrenceThreshold)
	case c.MaxConcurrentPreviews < 1:
		return bad("maxConcurrentPreviews", "must be at least 1, got %d", c.MaxConcurrentPreviews)
	case c.Proposals.ExpirySeconds < 0:
		return bad("proposals.expirySeconds", "must not be negative, got %d", c.Proposals.ExpirySeconds)
	case c.Listen == "":
		return bad("listen", "must not be empty")
	case c.MetricsListen == "":
		return bad("metricsListen", "must not be empty")
	case c.Listen == c.MetricsListen:
		return bad("metricsListen", "must differ from listen (%s)", c.Listen)
	}
	return nil
}

func absoluteURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return fmt.Errorf("%q must be an absolute http(s) URL", raw)
	}
	return nil
}
