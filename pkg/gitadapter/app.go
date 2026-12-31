// Package gitadapter assembles the controller of kaddie-git-adapter from its
// parts. cmd/kaddie-git-adapter adds the configuration file and the listener;
// the envtest suite runs the same assembly against a real API server.
package gitadapter

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitadapter/renderstep"
	"github.com/kaddieorg/kaddie/pkg/gitadapter/source"
	"github.com/kaddieorg/kaddie/pkg/githost"
	"github.com/kaddieorg/kaddie/pkg/gitpush"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	"github.com/kaddieorg/kaddie/pkg/killswitch"
	"github.com/kaddieorg/kaddie/pkg/render/sandbox"
	"github.com/kaddieorg/kaddie/pkg/sessions/ha"
	"github.com/kaddieorg/kaddie/pkg/tools/egress"
)

const (
	leaseDuration = 15 * time.Second
	renewDeadline = 10 * time.Second
	retryPeriod   = 2 * time.Second

	// clusterDomain lets a git host be a Service with an http:// URL.
	clusterDomain = "cluster.local"
)

// ErrLeaseLost: another replica may lead now, so the process must end.
var ErrLeaseLost = errors.New("leader lease lost")

type Config struct {
	Rest   *rest.Config
	Render renderstep.Settings
	// SandboxSocket is the render-sandbox container's.
	SandboxSocket string
	// GitCredentialsDir is where the Secret GitCredentialsSecret is mounted.
	GitCredentialsDir    string
	GitCredentialsSecret string
	// RenderDir and PushDir are emptied. The sandbox sees RenderDir at the same
	// path.
	RenderDir, PushDir string
	// RecheckInterval is how often an open pull request is looked at.
	RecheckInterval time.Duration
	HostKinds       githost.Kinds
	// GitClient builds the client of a git host's origin. nil means one with
	// kaddie-tools' address rules.
	GitClient func(*url.URL) (*egress.Client, error)
	// LeaseName is empty for a process that leads without an election.
	LeaseName string
	Identity  string
	// Signer signs the commits. nil leaves them unsigned.
	Signer *gitpush.Signer
	Log    *slog.Logger
}

type App struct {
	Registry *prometheus.Registry

	log      *slog.Logger
	cache    cache.Cache
	mode     *killswitch.Switch
	worker   *worker
	election ha.Runner

	synced, leaseObserved, stopping atomic.Bool
}

// New builds the parts. Nothing runs until Run.
func New(cfg Config) (*App, error) {
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		return nil, err
	}
	live, err := client.NewWithWatch(cfg.Rest, client.Options{Scheme: scheme})
	if err != nil {
		return nil, fmt.Errorf("kaddie.org client: %w", err)
	}
	disc, err := discovery.NewDiscoveryClientForConfig(cfg.Rest)
	if err != nil {
		return nil, fmt.Errorf("discovery client: %w", err)
	}
	a := &App{log: cfg.Log, Registry: prometheus.NewRegistry(), election: ha.Static{}}
	if a.cache, err = cache.New(cfg.Rest, cache.Options{
		Scheme:            scheme,
		DefaultNamespaces: map[string]cache.Config{ha.Namespace: {}},
	}); err != nil {
		return nil, fmt.Errorf("cache: %w", err)
	}

	gauge := killswitch.NewModeGauge()
	renders, pushes := renderstep.NewMetrics(), gitpush.NewMetrics()
	a.Registry.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}), gauge)
	if err := errors.Join(renders.Register(a.Registry), pushes.Register(a.Registry)); err != nil {
		return nil, err
	}
	a.mode = killswitch.New(killswitch.Config{Client: live, Mode: gauge, Logger: cfg.Log, OnChange: func() { a.worker.Recheck() }})

	gitClient := cfg.GitClient
	if gitClient == nil {
		gitClient = func(u *url.URL) (*egress.Client, error) {
			return egress.New(egress.Config{URL: u, ClusterDomain: clusterDomain, OnRefused: func(_ context.Context, addr string, _ bool) {
				cfg.Log.Warn("refused to connect to a git host", "host", u.Host, "address", addr)
			}})
		}
	}
	hosts := source.NewHosts(gitrepo.NewCredentials(cfg.GitCredentialsDir, cfg.GitCredentialsSecret), cfg.HostKinds, gitClient, cfg.Render.RepoBytes)
	a.worker = newWorker(a.cache, cfg.Log,
		renderstep.New(renderstep.Config{
			Settings: cfg.Render,
			Cached:   a.cache, Live: live, Mode: a.mode, Discovery: disc,
			Sandbox: sandbox.NewClient(cfg.SandboxSocket),
			Hosts:   hosts, WorkDir: cfg.RenderDir, Metrics: renders, Log: cfg.Log,
		}),
		gitpush.New(gitpush.Config{
			RepoBytes: cfg.Render.RepoBytes, RepoFiles: cfg.Render.RepoFiles, Expiry: cfg.Render.Expiry, RecheckInterval: cfg.RecheckInterval,
			Cached: a.cache, Live: live, Hosts: hosts, Signer: cfg.Signer,
			WorkDir: cfg.PushDir, Metrics: pushes, Log: cfg.Log,
		}))

	if cfg.LeaseName != "" {
		kube, err := kubernetes.NewForConfig(cfg.Rest)
		if err != nil {
			return nil, fmt.Errorf("lease client: %w", err)
		}
		a.election = ha.NewElector(ha.Config{
			Client: kube, LeaseName: cfg.LeaseName, Identity: cfg.Identity,
			LeaseDuration: leaseDuration, RenewDeadline: renewDeadline, RetryPeriod: retryPeriod, Log: cfg.Log,
		})
	}
	return a, nil
}

// Handler serves /livez, /readyz and /metrics. A standby is ready once it has
// seen who leads. The sandbox isn't part of readiness: without it a render is
// tried again until it answers.
func (a *App) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		reason := ""
		switch {
		case a.stopping.Load():
			reason = "shutting down"
		case !a.synced.Load():
			reason = "the SREProposal and SREConfig caches have not synced"
		case !a.leaseObserved.Load():
			reason = "lease not observed"
		}
		if reason != "" {
			http.Error(w, reason, http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.Handle("GET /metrics", promhttp.HandlerFor(a.Registry, promhttp.HandlerOpts{}))
	return mux
}

// Run leads or stands by until ctx ends, then stops the work before it gives
// up the lease. It returns an error when the process can't go on.
func (a *App) Run(ctx context.Context) error {
	defer a.stopping.Store(true)
	// Outlives ctx, so that the lease is held for as long as the work goes on.
	background, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	failed := make(chan error, 3)
	fail := func(err error) {
		select {
		case failed <- err:
		default:
		}
	}

	for _, watched := range []client.Object{&v1alpha1.SREProposal{}, &v1alpha1.SREConfig{}} {
		if _, err := a.cache.GetInformer(ctx, watched, cache.BlockUntilSynced(false)); err != nil {
			return fmt.Errorf("watch %T: %w", watched, err)
		}
	}
	go func() {
		if err := a.cache.Start(background); err != nil {
			fail(fmt.Errorf("cache: %w", err))
		}
	}()
	go a.mode.Watch(background)
	if !a.cache.WaitForCacheSync(ctx) {
		return nil
	}
	a.synced.Store(true)

	// working is held by the one goroutine that leads, and in the end by the
	// shutdown.
	working := make(chan struct{}, 1)
	elected := make(chan struct{})
	go func() {
		defer close(elected)
		if err := a.election.Run(background, ha.Hooks{
			LeaseObserved: func() { a.leaseObserved.Store(true) },
			Acquired: func(leading context.Context) {
				select {
				case working <- struct{}{}:
				case <-leading.Done():
					return
				}
				defer func() { <-working }()
				work, cancel := context.WithCancel(leading)
				defer cancel()
				defer context.AfterFunc(ctx, cancel)()
				a.log.Info("leading")
				if err := a.worker.Run(work); err != nil {
					fail(err)
				}
			},
			Lost: func() { fail(ErrLeaseLost) },
		}); err != nil {
			fail(err)
		}
	}()

	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	a.stopping.Store(true)
	working <- struct{}{}
	stop()
	<-elected
	return nil
}
