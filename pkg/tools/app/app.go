// Package app assembles kaddie-tools from its parts: the clients of the
// cluster, the redactor, discovery, the built-in tools, the source registry,
// the kill switch and the server. cmd/kaddie-tools adds the listeners and the
// certificate; the envtest suite runs the same assembly against a real API
// server.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	apiextensionsclient "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/metadata/metadatainformer"
	"k8s.io/client-go/openapi"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"
	crcache "sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/authn"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	"github.com/kaddieorg/kaddie/pkg/killswitch"
	proposalschema "github.com/kaddieorg/kaddie/pkg/proposal/schema"
	"github.com/kaddieorg/kaddie/pkg/redact"
	"github.com/kaddieorg/kaddie/pkg/tools/config"
	"github.com/kaddieorg/kaddie/pkg/tools/egress"
	"github.com/kaddieorg/kaddie/pkg/tools/git"
	httpsource "github.com/kaddieorg/kaddie/pkg/tools/http"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/discovery"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/events"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/logs"
	kubemetrics "github.com/kaddieorg/kaddie/pkg/tools/kube/metrics"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/objects"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/proposals"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/protections"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/topology"
	"github.com/kaddieorg/kaddie/pkg/tools/mcp"
	"github.com/kaddieorg/kaddie/pkg/tools/propose"
	"github.com/kaddieorg/kaddie/pkg/tools/registry"
	"github.com/kaddieorg/kaddie/pkg/tools/repos"
	"github.com/kaddieorg/kaddie/pkg/tools/server"
)

// SourceTypes are the external source types this build serves (kaddie-tools
// tab §7), besides the built-in git source, which New adds. A config naming
// any other type is refused at startup and on reload.
var SourceTypes = registry.Factories{
	config.TypeHTTP: httpsource.New,
	config.TypeMCP:  mcp.New,
}

const (
	// KubeQPS and KubeBurst lift client-go's defaults: discovery runs one
	// access review per type, and the reads of concurrent runs share the client.
	KubeQPS   = 50
	KubeBurst = 100

	redactTimeout  = 2 * time.Second
	tokenReviewTTL = 60 * time.Second
)

var crdGVR = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}

type Config struct {
	Rest      *rest.Config
	Key       []byte
	Namespace string
	// Tools is config.yaml as loaded; the registry reloads it from its path.
	// nil means the defaults and no sources, with no file to watch.
	Tools *config.File
	Log   *slog.Logger
	// GitCredentialsDir is where the Secret GitCredentialsSecret is mounted.
	GitCredentialsDir    string
	GitCredentialsSecret string
	// GitCacheDir and GitCacheBytes are the git cache volume and its size
	// limit. Without them the git source is unavailable with ConfigInvalid.
	GitCacheDir   string
	GitCacheBytes int64
	// GitClient builds the client of a git host's origin. nil means one with
	// the address rules of every source.
	GitClient func(*url.URL) (*egress.Client, error)
	// ExtraReady adds a check to /readyz, such as the TLS pair being readable.
	ExtraReady func() error
	// DiscoveryInterval defaults to discovery.DefaultInterval.
	DiscoveryInterval time.Duration
	// ModeMaxAge defaults to killswitch.DefaultMaxAge.
	ModeMaxAge time.Duration
}

type App struct {
	Server    *server.Server
	Registry  *prometheus.Registry
	Discovery *discovery.Service
	Sources   *registry.Registry

	log     *slog.Logger
	meta    metadata.Interface
	pcache  crcache.Cache
	pstore  *proposals.Store
	sw      *killswitch.Switch
	modeOK  atomic.Bool
	cacheOK atomic.Bool
}

// kubeConfig is the API server client's config. It ignores proxy variables
// in the environment, as the sources' client does (kaddie-tools tab §10.1).
func kubeConfig(c *rest.Config) *rest.Config {
	rc := rest.CopyConfig(c)
	rc.QPS, rc.Burst = KubeQPS, KubeBurst
	rc.Proxy = func(*http.Request) (*url.URL, error) { return nil, nil }
	return rc
}

// New builds the parts. Nothing runs until Run.
func New(cfg Config) (*App, error) {
	rc := kubeConfig(cfg.Rest)
	kube, err := kubernetes.NewForConfig(rc)
	if err != nil {
		return nil, fmt.Errorf("kube client: %w", err)
	}
	dyn, err := dynamic.NewForConfig(rc)
	if err != nil {
		return nil, fmt.Errorf("dynamic client: %w", err)
	}
	meta, err := metadata.NewForConfig(rc)
	if err != nil {
		return nil, fmt.Errorf("metadata client: %w", err)
	}
	ext, err := apiextensionsclient.NewForConfig(rc)
	if err != nil {
		return nil, fmt.Errorf("apiextensions client: %w", err)
	}
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		return nil, err
	}
	control, err := client.NewWithWatch(rc, client.Options{Scheme: scheme})
	if err != nil {
		return nil, fmt.Errorf("SREConfig client: %w", err)
	}
	log := cfg.Log
	if log == nil {
		log = slog.Default()
	}
	file := cfg.Tools
	if file == nil {
		c, err := config.Parse(nil)
		if err != nil {
			return nil, err
		}
		file = &config.File{Config: c}
	}
	d := file.Config.Defaults
	limits := server.Limits{MaxResultBytes: d.MaxResultBytes, MaxArgumentBytes: d.MaxArgumentBytes, Timeout: d.Timeout}

	a := &App{log: log, meta: meta}
	var svc *discovery.Service
	crds := &discovery.CRDs{
		Client:   ext.ApiextensionsV1().CustomResourceDefinitions(),
		Resource: func(group, kind string) (string, bool) { return svc.ResourceOf(group, kind) },
	}
	red, err := redact.New(redact.Config{Key: cfg.Key, CRDs: crds, Timeout: redactTimeout})
	if err != nil {
		return nil, err
	}
	a.pcache, a.pstore, err = proposals.Setup(context.Background(), rc, scheme, cfg.Namespace, red)
	if err != nil {
		return nil, err
	}
	svc = discovery.New(discovery.Config{
		Discovery: kube.Discovery(),
		Reviewer:  discovery.KubeReviewer{Client: kube},
		Proposals: a.pstore,
		Interval:  cfg.DiscoveryInterval,
		Log:       log,
	})
	a.Discovery = svc

	modeGauge := killswitch.NewModeGauge()
	a.sw = killswitch.New(killswitch.Config{Client: control, Mode: modeGauge, MaxAge: cfg.ModeMaxAge, Logger: log})
	reg, metrics, err := NewRegistry(red, modeGauge)
	if err != nil {
		return nil, err
	}
	a.Registry = reg
	registered := func(ctx context.Context) ([]v1alpha1.Repository, error) { return repositories(ctx, control) }
	gitClient := cfg.GitClient
	if gitClient == nil {
		gitClient = func(u *url.URL) (*egress.Client, error) {
			return egress.New(egress.Config{URL: u, ClusterDomain: file.Config.ClusterDomain, OnRefused: registry.OnRefused(log, metrics.Sources, config.GitName)})
		}
	}
	gitRepos := git.NewService(git.Deps{
		Repositories: registered,
		Credentials:  gitrepo.NewCredentials(cfg.GitCredentialsDir, cfg.GitCredentialsSecret),
		NewClient:    gitClient,
		Halted:       a.halted,
		CacheDir:     cfg.GitCacheDir, CacheBytes: cfg.GitCacheBytes,
		Log: log,
	})

	repoDeps := repos.Deps{Repositories: registered, Git: gitRepos, GitCredentialsSecret: cfg.GitCredentialsSecret, Redactor: red, Log: log}

	builtins := discovery.Tools(discovery.Deps{
		Service: svc,
		Schemas: discovery.KubeSchemas{CRDs: crds, OpenAPI: func() openapi.Client { return kube.Discovery().OpenAPIV3() }},
		Text:    red,
	})
	builtins = append(builtins, objects.Tools(objects.Deps{Dynamic: dyn, Types: svc, Redactor: red})...)
	builtins = append(builtins, events.Tools(events.Deps{Events: events.KubeLister{Client: kube}, Types: svc, Redactor: red})...)
	builtins = append(builtins, logs.Tools(logs.Deps{Source: logs.KubeSource{Client: kube}, Types: svc, Redactor: red, MaxResultBytes: limits.MaxResultBytes})...)
	builtins = append(builtins, topology.Tools(topology.Deps{Dynamic: dyn, Types: svc, Redactor: red})...)
	builtins = append(builtins, kubemetrics.Tools(kubemetrics.Deps{Dynamic: dyn, Types: svc, Redactor: red})...)
	builtins = append(builtins, protections.Tools()...)
	builtins = append(builtins, repos.Tools(repoDeps)...)
	builtins = append(builtins, propose.Tools(propose.Deps{
		Cluster: control, Namespace: cfg.Namespace, Redactor: red, Schemas: proposalschema.Vendored(), Types: svc, Dynamic: dyn, Git: gitRepos, GitCredentialsSecret: cfg.GitCredentialsSecret, Expiry: file.Config.Proposals.Expiry,
	})...)

	types := maps.Clone(SourceTypes)
	types[config.TypeGit] = gitRepos.Factory
	a.Sources, err = registry.New(registry.Options{File: file, Builtins: builtins, Types: types, Log: log, Metrics: metrics.Sources})
	if err != nil {
		return nil, err
	}

	a.Server = server.New(server.Config{
		Authn: authn.NewAuthenticator(authn.AuthenticatorConfig{
			Reviewer: authn.NewKubeTokenReviewer(kube), Audience: authn.ToolsAudience, TTL: tokenReviewTTL, Log: log,
		}),
		Catalog: a.Sources.Store(), Mode: a.sw, Redactor: red, Proposals: a.pstore, Repositories: repoDeps.Registered,
		RepositoryHealth: repoDeps.Health, GitCredentialsSecret: cfg.GitCredentialsSecret,
		Limits: limits, Metrics: metrics.Server, Log: log,
		Ready: func() error { return a.ready(cfg.ExtraReady) },
	})
	return a, nil
}

// repositories reads the registered repositories from the API server. No
// SREConfig means none.
func repositories(ctx context.Context, c client.Reader) ([]v1alpha1.Repository, error) {
	var cfg v1alpha1.SREConfig
	if err := c.Get(ctx, client.ObjectKey{Name: v1alpha1.SREConfigName}, &cfg); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	return cfg.Spec.Repositories, nil
}

func (a *App) halted(ctx context.Context) bool {
	m, _ := a.sw.Mode(ctx)
	return m != v1alpha1.ModeEnabled && m != v1alpha1.ModeExecutionPaused
}

// Metrics are the collectors of the server and of the source registry.
type Metrics struct {
	Server  *server.Metrics
	Sources *registry.Metrics
}

// NewRegistry is the registry kaddie-tools serves: the Go and process
// collectors, the redactor's, the mode gauge, the server's and the source
// registry's.
func NewRegistry(red *redact.Redactor, mode *prometheus.GaugeVec) (*prometheus.Registry, Metrics, error) {
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	reg.MustRegister(red.Collectors()...)
	reg.MustRegister(mode)
	m := Metrics{Server: server.NewMetrics()}
	m.Sources = registry.NewMetrics(m.Server.Rejected)
	if err := m.Server.Register(reg); err != nil {
		return nil, Metrics{}, err
	}
	if err := m.Sources.Register(reg); err != nil {
		return nil, Metrics{}, err
	}
	return reg, m, nil
}

func (a *App) MetricsHandler() http.Handler { return server.MetricsHandler(a.Registry) }

func (a *App) ready(extra func() error) error {
	switch {
	case !a.modeOK.Load():
		return errors.New("the SREConfig has not been read yet")
	case !a.cacheOK.Load():
		return errors.New("the SREProposal cache has not synced")
	case !a.Discovery.Ready():
		return errors.New("the first API discovery snapshot is not built")
	}
	if extra != nil {
		return extra()
	}
	return nil
}

// Run starts the watches and loops and returns when ctx ends, or when the
// proposal cache stops.
func (a *App) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errc := make(chan error, 1)
	go a.sw.Watch(ctx)
	go a.Discovery.Run(ctx)
	go a.Sources.Run(ctx)
	go func() { errc <- a.pcache.Start(ctx) }()
	go a.confirmModeRead(ctx)
	go func() {
		if a.pcache.WaitForCacheSync(ctx) {
			a.cacheOK.Store(true)
			if err := proposals.OnReadProposalChange(ctx, a.pcache, a.Discovery.Trigger); err != nil && ctx.Err() == nil {
				a.log.Error("proposal watch", "error", err.Error())
			}
		}
	}()
	crds := metadatainformer.NewFilteredMetadataInformer(a.meta, crdGVR, "", 0, cache.Indexers{}, nil)
	if _, err := crds.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(any) { a.Discovery.Trigger() },
		UpdateFunc: func(_, _ any) { a.Discovery.Trigger() },
		DeleteFunc: func(any) { a.Discovery.Trigger() },
	}); err != nil {
		return fmt.Errorf("CRD watch: %w", err)
	}
	go crds.Informer().Run(ctx.Done())
	select {
	case <-ctx.Done():
		return nil
	case err := <-errc:
		return err
	}
}

func (a *App) confirmModeRead(ctx context.Context) {
	for ctx.Err() == nil {
		if _, err := a.sw.Mode(ctx); err == nil {
			a.modeOK.Store(true)
			return
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}
