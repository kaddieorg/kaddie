// Package app assembles kaddie-ui: it parses flags and config.yaml, wires the
// server and the route packages, and serves until the context ends.
package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/kaddieorg/kaddie/pkg/servingcert"
	"github.com/kaddieorg/kaddie/pkg/ui/exec"
	"github.com/kaddieorg/kaddie/pkg/ui/server"
	"github.com/kaddieorg/kaddie/pkg/ui/startup"
	"github.com/kaddieorg/kaddie/pkg/version"
)

const (
	// DefaultKubeCAFile is where the chart mounts the kube-root-ca.crt
	// ConfigMap. The pod has automountServiceAccountToken off, so the
	// in-cluster /var/run/secrets/kubernetes.io/serviceaccount/ca.crt does
	// not exist; --kube-ca-file overrides this.
	DefaultKubeCAFile = "/var/run/secrets/kaddie/kube-ca/ca.crt"

	shutdownTimeout = 10 * time.Second
	readHeaderLimit = 10 * time.Second
	readLimit       = 30 * time.Second
	idleLimit       = 120 * time.Second
)

// Flags are the command line. KubeAPIServer is "" until resolveKube fills it
// from the in-cluster environment.
type Flags struct {
	Config        string
	KubeAPIServer string
	KubeCAFile    string
}

// Run parses args, loads the config, serves until ctx is done and shuts down
// gracefully. Errors from flags and config wrap ErrBadConfig. web is the built
// SPA with index.html at its root.
func Run(ctx context.Context, args []string, web fs.FS, stderr io.Writer) error {
	var f Flags
	fset := flag.NewFlagSet("kaddie-ui", flag.ContinueOnError)
	fset.SetOutput(stderr)
	fset.StringVar(&f.Config, "config", "/etc/kaddie-ui/config.yaml", "path to config.yaml")
	fset.StringVar(&f.KubeAPIServer, "kube-apiserver", "", "kube-apiserver URL; default https://$KUBERNETES_SERVICE_HOST:$KUBERNETES_SERVICE_PORT")
	fset.StringVar(&f.KubeCAFile, "kube-ca-file", DefaultKubeCAFile, "CA bundle that verifies the kube-apiserver (the kube-root-ca.crt ConfigMap mounted by the chart)")
	showVersion := fset.Bool("version", false, "print the version and exit")
	if err := fset.Parse(args); err != nil {
		return fmt.Errorf("%w: %w", ErrBadConfig, err)
	}
	if *showVersion {
		fmt.Println(version.String("kaddie-ui"))
		return nil
	}
	cfg, err := LoadConfig(f.Config)
	if err != nil {
		return err
	}
	if f.KubeAPIServer, err = resolveKube(f.KubeAPIServer, os.Getenv); err != nil {
		return err
	}

	log := slog.New(slog.NewJSONHandler(stderr, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				a.Key = "ts"
			}
			return a
		},
	}))
	srv, err := Build(cfg, f, web, log)
	if err != nil {
		return err
	}
	return serve(ctx, cfg, srv, log)
}

func resolveKube(flagValue string, getenv func(string) string) (string, error) {
	if flagValue != "" {
		return flagValue, absoluteURL(flagValue)
	}
	host, port := getenv("KUBERNETES_SERVICE_HOST"), getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return "", fmt.Errorf("%w: kube-apiserver address: set --kube-apiserver, or run in a cluster so KUBERNETES_SERVICE_HOST and KUBERNETES_SERVICE_PORT exist", ErrBadConfig)
	}
	return "https://" + net.JoinHostPort(host, port), nil
}

// Build wires the server and the route packages.
func Build(cfg *Config, f Flags, web fs.FS, log *slog.Logger) (*server.Server, error) {
	origin, err := server.Origin(cfg.OIDC.Issuer)
	if err != nil {
		return nil, fmt.Errorf("%w: oidc.issuer: %w", ErrBadConfig, err)
	}
	gate := startup.NewGate(log)
	srv, err := server.New(server.Config{
		Log: log, Version: version.Version, IssuerOrigin: origin, Web: web,
		Ready: gate,
	})
	if err != nil {
		return nil, err
	}
	mux := srv.Mux()
	if err := wireAuthAndProxy(cfg, f, srv, log, gate); err != nil {
		return nil, err
	}
	exec.New(exec.Deps{
		Log: log, Metrics: srv.Metrics,
		KubeAPIServer: f.KubeAPIServer, KubeCAFile: f.KubeCAFile,
		MaxConcurrentPreviews: cfg.MaxConcurrentPreviews, ProposalExpirySeconds: cfg.Proposals.ExpirySeconds,
		AgentReadOwnership: cfg.AgentRead.Ownership,
	}).Routes(mux)
	return srv, nil
}

func serve(ctx context.Context, cfg *Config, srv *server.Server, log *slog.Logger) error {
	api := &http.Server{
		Addr: cfg.Listen, Handler: srv.Handler(),
		ReadHeaderTimeout: readHeaderLimit, ReadTimeout: readLimit, IdleTimeout: idleLimit,
	}
	useTLS := cfg.TLS.CertFile != ""
	if useTLS {
		tlsCfg, err := servingcert.TLSConfig(cfg.TLS.CertFile, cfg.TLS.KeyFile)
		if err != nil {
			return fmt.Errorf("TLS key pair %s, %s: %w", cfg.TLS.CertFile, cfg.TLS.KeyFile, err)
		}
		api.TLSConfig = tlsCfg
	}
	metrics := &http.Server{Addr: cfg.MetricsListen, Handler: srv.MetricsHandler(), ReadHeaderTimeout: readHeaderLimit}

	errc := make(chan error, 2)
	go func() {
		if useTLS {
			errc <- api.ListenAndServeTLS("", "")
		} else {
			errc <- api.ListenAndServe()
		}
	}()
	go func() { errc <- metrics.ListenAndServe() }()
	log.Info("kaddie-ui serving", "listen", cfg.Listen, "metrics", cfg.MetricsListen, "tls", useTLS, "version", version.Version)

	var runErr error
	select {
	case <-ctx.Done():
	case runErr = <-errc:
	}
	srv.Drain()
	down, stop := context.WithTimeout(context.Background(), shutdownTimeout)
	defer stop()
	for _, s := range []*http.Server{api, metrics} {
		_ = s.Shutdown(down)
	}
	if errors.Is(runErr, http.ErrServerClosed) {
		runErr = nil
	}
	return runErr
}
