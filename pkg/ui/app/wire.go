package app

import (
	"fmt"
	"log/slog"

	"github.com/kaddieorg/kaddie/pkg/ui/authn"
	"github.com/kaddieorg/kaddie/pkg/ui/proxy"
	"github.com/kaddieorg/kaddie/pkg/ui/server"
	"github.com/kaddieorg/kaddie/pkg/ui/startup"
	"github.com/kaddieorg/kaddie/pkg/ui/upstream"
	"github.com/kaddieorg/kaddie/pkg/version"
)

func wireAuthAndProxy(cfg *Config, f Flags, srv *server.Server, log *slog.Logger, gate *startup.Gate) error {
	kubeRT := upstream.NewTransport(f.KubeCAFile, upstream.Options{})
	componentRT := upstream.NewTransport(cfg.CAFile, upstream.Options{})
	token := upstream.NewTokenFile(cfg.SessionsTokenFile)

	issuer := authn.NewIssuer(authn.IssuerConfig{
		URL: cfg.OIDC.Issuer, ClientID: cfg.OIDC.ClientID,
		SecretFile: cfg.OIDC.ClientSecretFile, CAFile: cfg.OIDC.CAFile, Metrics: srv.Metrics,
	})
	reviewer := authn.NewReviewer(authn.ReviewerDeps{
		KubeAPIServer: f.KubeAPIServer, Transport: kubeRT, Metrics: srv.Metrics, Version: version.Version,
	})

	authn.New(authn.Deps{
		Log: log, Metrics: srv.Metrics,
		Public: authn.PublicConfig{
			Issuer: cfg.OIDC.Issuer, ClientID: cfg.OIDC.ClientID, Scopes: cfg.OIDC.Scopes,
			InboxRefreshSeconds: cfg.InboxRefreshSeconds, MaxConcurrentPreviews: cfg.MaxConcurrentPreviews,
			ClientErrorReporting: cfg.ClientErrorReporting, ProposalExpirySeconds: cfg.Proposals.ExpirySeconds,
			RecurrenceThreshold: cfg.RecurrenceThreshold,
			Version:             version.Version,
		},
		Issuer: issuer, Reviewer: reviewer, ClientErrorReporting: cfg.ClientErrorReporting,
	}).Routes(srv.Mux())

	px, err := proxy.New(proxy.Deps{
		Log: log, Metrics: srv.Metrics, Version: version.Version, Reviewer: reviewer,
		KubeAPIServer: f.KubeAPIServer, KubeTransport: kubeRT,
		SessionsURL: cfg.SessionsURL, SessionsTransport: componentRT, Token: token,
		ToolsURL: cfg.ToolsURL, ToolsTransport: componentRT, ToolsToken: upstream.NewTokenFile(cfg.ToolsTokenFile),
	})
	if err != nil {
		return fmt.Errorf("%w: %w", ErrBadConfig, err)
	}
	px.Routes(srv.Mux())

	gate.Add(startup.Checks(startup.Deps{
		Issuer: issuer.Load, IssuerURL: cfg.OIDC.Issuer, ClientID: cfg.OIDC.ClientID,
		SecretFile: cfg.OIDC.ClientSecretFile, SecretName: cfg.OIDC.ClientSecretName,
		KubeAPIServer: f.KubeAPIServer, KubeTransport: kubeRT,
		SessionsURL: cfg.SessionsURL, SessionsTransport: componentRT, Token: token,
	})...)
	return nil
}
