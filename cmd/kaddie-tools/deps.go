package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"k8s.io/client-go/rest"

	"github.com/kaddieorg/kaddie/pkg/tools/app"
	"github.com/kaddieorg/kaddie/pkg/tools/server"
)

const (
	shutdownTimeout = 10 * time.Second
	readHeaderLimit = 10 * time.Second
	readLimit       = 30 * time.Second
	idleLimit       = 120 * time.Second
)

func newAPIServer(addr string, h http.Handler, tlsCfg *tls.Config) *http.Server {
	return &http.Server{
		Addr: addr, Handler: h, TLSConfig: tlsCfg,
		ReadHeaderTimeout: readHeaderLimit, ReadTimeout: readLimit, IdleTimeout: idleLimit,
	}
}

func serve(ctx context.Context, st *settings, f flags, key []byte, tlsCfg *tls.Config, log *slog.Logger) error {
	restCfg, err := rest.InClusterConfig()
	if err != nil {
		return fmt.Errorf("in-cluster kube config: %w", err)
	}
	a, err := app.New(app.Config{
		Rest: restCfg, Key: key, Namespace: f.namespace, Log: log, ProposalExpiry: st.ProposalExpiry,
		Limits: server.Limits{MaxResultBytes: st.MaxResultBytes, MaxArgumentBytes: st.MaxArgumentBytes, Timeout: st.Timeout},
		ExtraReady: func() error {
			if _, err := tlsCfg.GetCertificate(nil); err != nil {
				return errors.New("the TLS key pair is not readable")
			}
			return nil
		},
	})
	if err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errc := make(chan error, 4)
	go func() { errc <- a.Run(ctx) }()

	api := newAPIServer(f.apiAddr, a.Server.Handler(), tlsCfg)
	health := &http.Server{Addr: f.healthAddr, Handler: a.Server.Health(), ReadHeaderTimeout: readHeaderLimit}
	metrics := &http.Server{Addr: f.metricsAddr, Handler: a.MetricsHandler(), ReadHeaderTimeout: readHeaderLimit}
	go func() { errc <- api.ListenAndServeTLS("", "") }()
	go func() { errc <- health.ListenAndServe() }()
	go func() { errc <- metrics.ListenAndServe() }()
	log.Info("kaddie-tools serving", "api", f.apiAddr, "health", f.healthAddr, "metrics", f.metricsAddr, "catalog", a.CatalogHash)

	var runErr error
	select {
	case <-ctx.Done():
	case runErr = <-errc:
		cancel()
	}
	down, stop := context.WithTimeout(context.Background(), shutdownTimeout)
	defer stop()
	for _, s := range []*http.Server{api, health, metrics} {
		_ = s.Shutdown(down)
	}
	if errors.Is(runErr, http.ErrServerClosed) {
		runErr = nil
	}
	return runErr
}
