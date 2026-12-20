package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/authn"
	"github.com/kaddieorg/kaddie/pkg/killswitch"
	"github.com/kaddieorg/kaddie/pkg/session/queue"
	"github.com/kaddieorg/kaddie/pkg/sessions/ha"
	"github.com/kaddieorg/kaddie/pkg/sessions/journal"
	"github.com/kaddieorg/kaddie/pkg/sessions/quota"
	"github.com/kaddieorg/kaddie/pkg/sessions/rebuild"
	"github.com/kaddieorg/kaddie/pkg/sessions/retention"
	"github.com/kaddieorg/kaddie/pkg/sessions/triggers"
	"github.com/kaddieorg/kaddie/pkg/sessions/webhooks"
	"github.com/kaddieorg/kaddie/pkg/sessionstore"
	"github.com/kaddieorg/kaddie/pkg/trigger"
)

// Reasons a process stops leading, for the leader.lost audit event and the
// error Run returns.
var (
	ErrLeaseLost = errors.New("leader lease lost")
	ErrFenced    = errors.New("store reports another writer")
)

// AppConfig is the part of config.yaml the process runs on, plus the flags.
type AppConfig struct {
	ElectLeader bool
	LeaseName   string
	Identity    string

	LeaseDuration, RenewDeadline, RetryPeriod time.Duration

	ClaimMaxWait, DedupeWindow, TokenReviewTTL, AccessReviewTTL time.Duration

	MaxAttempts, LeaseSeconds, MaxConcurrentRuns, MaxTriggerRunsPerDay int

	// RetentionDays is retentionDays; zero keeps sessions forever.
	// RetentionInterval is proposalRetention.interval (15 min when zero),
	// ProposalRetention proposalRetention.retention and ProposalExpiry
	// proposals.expirySeconds (zero: proposals never expire).
	RetentionDays                                        int
	RetentionInterval, ProposalRetention, ProposalExpiry time.Duration
	// StartsPerHour is quotas.human.startsPerHour; zero means 20.
	StartsPerHour int

	// AppendTimeout and SummaryInterval take the journal defaults when zero.
	AppendTimeout, SummaryInterval time.Duration

	// DrainDelay is how long the API keeps serving after /readyz fails
	// (5 s), and InflightTimeout how long in-flight requests get to finish
	// (15 s): Session Store §3.6.
	DrainDelay, InflightTimeout time.Duration

	// Read holds api.follow and api.list; zero fields take the defaults.
	Read ReadConfig

	Triggers TriggersConfig
}

// TriggersConfig is the triggers and webhooks sections of config.yaml the
// evaluator runs on. Zero values take the evaluator's defaults.
type TriggersConfig struct {
	CELCostLimit           uint64
	CELTimeout, Resync     time.Duration
	StatusMinInterval      time.Duration
	MaxInstancesPerTrigger int
	// ProposalOutcomeEnabled is triggers.proposalOutcome.enabled: the leader
	// creates the proposal-outcome SRETrigger when true and removes the one it
	// created when false.
	ProposalOutcomeEnabled bool
	WebhooksEnabled        bool
	WebhookSecrets         []string
	// WebhookRateLimitPerMinute is webhooks.rateLimitPerMinute. WebhookSecretsDir
	// is where the Secrets are mounted; empty means webhooks.SecretsDir.
	WebhookRateLimitPerMinute int
	WebhookSecretsDir         string
}

// Deps are the things the App needs from outside the process.
type Deps struct {
	Store sessionstore.Store
	// Kube serves the Lease. Control reads and watches SREConfig.
	Kube    kubernetes.Interface
	Control client.WithWatch
	// Dynamic reads whatever a trigger watches. Nil disables the trigger
	// evaluator.
	Dynamic dynamic.Interface

	TokenReviewer  authn.TokenReviewer
	AccessReviewer authn.AccessReviewer

	// Registry gets every collector. The caller adds the Go and process ones.
	Registry *prometheus.Registry

	// API is the listener for port 8443. It is wrapped in TLS with TLS.
	API   net.Listener
	TLS   *tls.Config
	Probe net.Listener
	// Webhooks is the listener for the webhook port, wrapped in the same TLS
	// config. Nil, with webhooks disabled, means no webhook server exists.
	Webhooks net.Listener

	Log *slog.Logger
	// Exit is called once, at the moment the process must stop because it can
	// no longer lead. The real one exits non-zero.
	Exit func(error)
	Now  func() time.Time
}

// App is one kaddie-sessions process: the stores, the scheduler, the API and
// the probes, run through the lifecycle of Session Store §3.6 and §13.
type App struct {
	cfg  AppConfig
	deps Deps
	log  *slog.Logger

	journal *journal.Journal
	sched   *queue.Scheduler
	mode    *killswitch.Switch
	quota   *quota.Limiter
	srv     *Server
	life    *Lifecycle
	runner  ha.Runner
	seconds prometheus.Histogram
	cleanup *retention.Loop
	trig    *triggers.Evaluator
	trigInf *triggers.KubeInformers
	outcome *triggers.ProposalOutcome
	hooks   *webhooks.Handler

	fatalOnce sync.Once
	fatalCh   chan struct{}
	fatalErr  error

	mu        sync.Mutex
	stopping  bool
	sweepStop context.CancelFunc
	sweepDone chan struct{}
}

func NewApp(cfg AppConfig, d Deps) (*App, error) {
	if cfg.DrainDelay == 0 {
		cfg.DrainDelay = 5 * time.Second
	}
	if cfg.InflightTimeout == 0 {
		cfg.InflightTimeout = 15 * time.Second
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	if d.Registry == nil {
		d.Registry = prometheus.NewRegistry()
	}
	a := &App{cfg: cfg, deps: d, log: d.Log, fatalCh: make(chan struct{})}

	phase := PhaseStandby
	if !cfg.ElectLeader {
		phase = PhaseRebuilding
	}
	a.life = NewLifecycle(phase)

	am, jm, qm, hm := NewMetrics(), journal.NewMetrics(), queue.NewMetrics(), ha.NewMetrics()
	authnMetrics := authn.NewMetrics()
	a.seconds = rebuild.NewSeconds()
	gauge := killswitch.NewModeGauge()
	for _, c := range []interface {
		Register(prometheus.Registerer) error
	}{am, jm, qm, hm, authnMetrics} {
		if err := c.Register(d.Registry); err != nil {
			return nil, fmt.Errorf("register metrics: %w", err)
		}
	}
	deleted := retention.NewDeletedCounter()
	for _, reason := range retention.Reasons {
		deleted.WithLabelValues(string(reason))
	}
	lastRun := retention.NewLastRunGauge()
	for _, c := range []prometheus.Collector{a.seconds, gauge, deleted, lastRun} {
		if err := d.Registry.Register(c); err != nil {
			return nil, fmt.Errorf("register metrics: %w", err)
		}
	}

	a.mode = killswitch.New(killswitch.Config{
		Client: d.Control, Now: d.Now, Mode: gauge, Logger: d.Log,
		OnChange: func() {
			a.sched.Wake()
			if a.trig != nil {
				a.trig.Wake()
			}
		},
	})
	a.journal = journal.New(journal.Config{
		Store: d.Store, Now: d.Now, AppendTimeout: cfg.AppendTimeout, SummaryInterval: cfg.SummaryInterval,
		OnConflict: func(error) { a.fatal(ErrFenced) },
		Metrics:    jm, Logger: d.Log,
	})
	a.sched = queue.New(queue.Config{
		MaxAttempts: cfg.MaxAttempts, LeaseSeconds: cfg.LeaseSeconds, MaxConcurrentRuns: cfg.MaxConcurrentRuns,
		MaxTriggerRunsPerDay: cfg.MaxTriggerRunsPerDay, ClaimMaxWait: cfg.ClaimMaxWait, DedupeWindow: cfg.DedupeWindow,
		Now: d.Now, Mode: a.mode, Metrics: qm, Logger: d.Log,
	}, a.journal)

	a.cleanup = &retention.Loop{
		Sessions: &retention.Sessions{Source: a.journal, Delete: a.sched.DeleteSessionIf, Days: cfg.RetentionDays, Now: d.Now, Log: d.Log},
		Proposals: &retention.Proposals{
			Client: d.Control, Retention: cfg.ProposalRetention, Expiry: cfg.ProposalExpiry, Deleted: deleted, Now: d.Now,
		},
		Interval: cfg.RetentionInterval, LastRun: lastRun, Now: d.Now, Log: d.Log,
	}

	if d.Dynamic != nil {
		tm := triggers.NewMetrics()
		if err := tm.Register(d.Registry); err != nil {
			return nil, fmt.Errorf("register metrics: %w", err)
		}
		disc := &triggers.KubeDiscovery{Client: d.Kube.Discovery(), Now: d.Now}
		a.trigInf = &triggers.KubeInformers{Client: d.Dynamic}
		a.trig = triggers.New(triggers.Config{
			Sessions: triggers.QueueSessions{Sched: a.sched}, Store: triggers.SessionStoreInstances{Store: d.Store}, Gate: a.mode,
			Discovery: disc, Access: triggers.KubeAccess{Client: d.Kube}, Informers: a.trigInf,
			Status: triggers.KubeStatus{Client: d.Control}, Owners: triggers.KubeOwners{Dynamic: d.Dynamic, Discovery: disc},
			Limits: trigger.Limits{CostLimit: cfg.Triggers.CELCostLimit, Timeout: cfg.Triggers.CELTimeout},
			Resync: cfg.Triggers.Resync, StatusMinInterval: cfg.Triggers.StatusMinInterval,
			MaxInstancesPerTrigger: cfg.Triggers.MaxInstancesPerTrigger,
			WebhooksEnabled:        cfg.Triggers.WebhooksEnabled, WebhookSecrets: cfg.Triggers.WebhookSecrets,
			Now: d.Now, Metrics: tm, Log: d.Log,
		})
		a.cleanup.Instances = a.trig
	}

	if d.Control != nil {
		a.outcome = &triggers.ProposalOutcome{Client: d.Control, Enabled: cfg.Triggers.ProposalOutcomeEnabled, Log: d.Log}
	}

	a.quota = quota.New(cfg.StartsPerHour, d.Now)
	a.srv = New(Config{
		Quota: a.quota, Store: d.Store,
		Journal: a.journal, Sched: a.sched, Mode: a.mode, Life: a.life, Metrics: am, Log: d.Log, AuthnMetrics: authnMetrics,
		Authn: authn.NewAuthenticator(authn.AuthenticatorConfig{Reviewer: d.TokenReviewer, TTL: cfg.TokenReviewTTL, Now: d.Now, Metrics: authnMetrics, Log: d.Log}),
		Authz: authn.NewAuthorizer(authn.AuthorizerConfig{Reviewer: d.AccessReviewer, TTL: cfg.AccessReviewTTL, Now: d.Now, Metrics: authnMetrics, Log: d.Log}),
		Ping: func(ctx context.Context) error {
			_, err := d.Store.ListSummaries(ctx, sessionstore.PageRequest{Limit: 1})
			return err
		},
		Now:  d.Now,
		Read: cfg.Read,
	})
	if a.trig != nil {
		a.srv.Triggers = a.trig
	}
	if d.Webhooks != nil {
		if a.trig == nil {
			return nil, errors.New("a webhook listener needs the trigger evaluator, which needs a dynamic client")
		}
		wm := webhooks.NewMetrics()
		if err := wm.Register(d.Registry); err != nil {
			return nil, fmt.Errorf("register metrics: %w", err)
		}
		a.hooks = webhooks.New(webhooks.Config{
			Evaluator: a.trig, RateLimitPerMinute: cfg.Triggers.WebhookRateLimitPerMinute, SecretsDir: cfg.Triggers.WebhookSecretsDir,
			Serving: func() bool { return a.life.Phase() == PhaseServing },
			Metrics: wm, Log: d.Log, Now: d.Now,
		})
	}

	if cfg.ElectLeader {
		a.runner = ha.NewElector(ha.Config{
			Client: d.Kube, LeaseName: cfg.LeaseName, Identity: cfg.Identity,
			LeaseDuration: cfg.LeaseDuration, RenewDeadline: cfg.RenewDeadline, RetryPeriod: cfg.RetryPeriod,
			Metrics: hm, Log: d.Log,
		})
	} else {
		a.runner = ha.Static{Metrics: hm}
	}
	return a, nil
}

// Server returns the router.
func (a *App) Server() *Server { return a.srv }

// Scheduler and Journal expose the leader state to tests.
func (a *App) Scheduler() *queue.Scheduler { return a.sched }
func (a *App) Journal() *journal.Journal   { return a.journal }
func (a *App) Lifecycle() *Lifecycle       { return a.life }

func (a *App) fatal(reason error) {
	a.fatalOnce.Do(func() {
		a.life.Set(PhaseStopped)
		a.fatalErr = reason
		if errors.Is(reason, ErrLeaseLost) || errors.Is(reason, ErrFenced) {
			a.log.Error("leader.lost", "audit", true, "event", "leader.lost", "reason", reason.Error(), "identity", a.cfg.Identity)
		} else {
			a.log.Error("leader work failed, exiting", "error", reason.Error())
		}
		a.srv.EndFollows(EndLeaderLost)
		close(a.fatalCh)
		if a.deps.Exit != nil {
			a.deps.Exit(reason)
		}
	})
}

func (a *App) lead(ctx context.Context) {
	a.log.Info("leader.acquired", "audit", true, "event", "leader.acquired", "identity", a.cfg.Identity)
	a.life.Set(PhaseRebuilding)
	go a.mode.Watch(ctx)
	if err := rebuild.Run(ctx, rebuild.Deps{Mode: a.mode, Journal: a.journal, Scheduler: a.sched, Seconds: a.seconds, Log: a.log}); err != nil {
		if ctx.Err() == nil {
			a.fatal(err)
		}
		return
	}
	a.quota.Load(a.journal.Snapshot())
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stopping {
		return
	}
	sweepCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	a.sweepStop, a.sweepDone = stop, done
	var work sync.WaitGroup
	defer func() {
		go func() {
			work.Wait()
			close(done)
		}()
	}()
	if a.trig != nil {
		if err := a.trig.Load(ctx); err != nil {
			stop()
			a.fatal(err)
			return
		}
	}
	if a.outcome != nil {
		// In the background, ahead of the evaluator: a failure retries on a
		// backoff and never holds up serving.
		work.Add(1)
		go func() {
			defer work.Done()
			a.outcome.Run(sweepCtx)
		}()
	}
	work.Add(2)
	go func() {
		defer work.Done()
		a.sched.Run(sweepCtx)
	}()
	go func() {
		defer work.Done()
		a.cleanup.Run(sweepCtx)
	}()
	if a.trig != nil {
		work.Add(1)
		go func() {
			defer work.Done()
			a.trig.Run(sweepCtx)
		}()
		stopFeed, err := triggers.WatchTriggers(a.trigInf, a.cfg.Triggers.Resync, a.trig)
		if err != nil {
			stop()
			a.fatal(err)
			return
		}
		go func() {
			<-sweepCtx.Done()
			stopFeed()
		}()
	}
	if a.life.Phase() == PhaseRebuilding {
		a.life.Set(PhaseServing)
	}
}

func (a *App) stopSweeper() {
	a.mu.Lock()
	a.stopping = true
	stop, done := a.sweepStop, a.sweepDone
	a.mu.Unlock()
	if stop != nil {
		stop()
		<-done
	}
}

// The webhook listener faces senders outside the cluster. A whole request,
// headers and a body of at most 64 KiB, gets 30 s, ample on any link a
// sender uses, so a trickled body cannot hold a connection. A keep-alive
// connection idle for 60 s is closed.
const (
	webhookReadTimeout = 30 * time.Second
	webhookIdleTimeout = 60 * time.Second
)

// Run serves until ctx ends (SIGTERM), then hands over as Session Store §3.6
// describes, and returns nil. It returns an error at once, without handing
// over, when the process can no longer lead.
func (a *App) Run(ctx context.Context) error {
	httpLog := slog.NewLogLogger(a.log.Handler(), slog.LevelWarn)
	api := &http.Server{Handler: a.srv.Handler(), ReadHeaderTimeout: 10 * time.Second, ErrorLog: httpLog}
	probes := &http.Server{Handler: a.srv.Probes(a.deps.Registry), ReadHeaderTimeout: 10 * time.Second, ErrorLog: httpLog}
	serveErr := make(chan error, 2)
	serve := func(s *http.Server, l net.Listener) {
		if err := s.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}
	apiL := a.deps.API
	if a.deps.TLS != nil {
		apiL = tls.NewListener(apiL, a.deps.TLS)
	}
	go serve(api, apiL)
	go serve(probes, a.deps.Probe)
	var hooks *http.Server
	if a.hooks != nil {
		hooks = &http.Server{
			Handler: a.hooks, ReadHeaderTimeout: 10 * time.Second, ErrorLog: httpLog,
			ReadTimeout: webhookReadTimeout, IdleTimeout: webhookIdleTimeout,
		}
		hooksL := a.deps.Webhooks
		if a.deps.TLS != nil {
			hooksL = tls.NewListener(hooksL, a.deps.TLS)
		}
		go serve(hooks, hooksL)
	}

	electCtx, stopElection := context.WithCancel(context.WithoutCancel(ctx))
	defer stopElection()
	electDone := make(chan struct{})
	go func() {
		defer close(electDone)
		err := a.runner.Run(electCtx, ha.Hooks{
			LeaseObserved: a.life.SetLeaseObserved,
			Acquired:      a.lead,
			Lost:          func() { a.fatal(ErrLeaseLost) },
		})
		if err != nil {
			a.fatal(err)
		}
	}()

	select {
	case <-ctx.Done():
		return a.handover(api, hooks, probes, stopElection, electDone)
	case <-a.fatalCh:
	case err := <-serveErr:
		a.fatal(err)
	}
	_ = api.Close()
	closeIf(hooks)
	_ = probes.Close()
	stopElection()
	<-electDone
	return a.fatalErr
}

func closeIf(s *http.Server) {
	if s != nil {
		_ = s.Close()
	}
}

func (a *App) handover(api, hooks, probes *http.Server, stopElection context.CancelFunc, electDone <-chan struct{}) error {
	a.life.SetShuttingDown()
	select {
	case <-time.After(a.cfg.DrainDelay):
	case <-a.fatalCh:
		_ = api.Close()
		closeIf(hooks)
		_ = probes.Close()
		return a.fatalErr
	}

	a.stopSweeper()
	a.life.Set(PhaseDraining)
	a.srv.EndFollows(EndServerShutdown)

	shut, cancel := context.WithTimeout(context.Background(), a.cfg.InflightTimeout)
	defer cancel()
	if err := api.Shutdown(shut); err != nil {
		a.log.Warn("in-flight requests did not finish in time", "error", err)
		_ = api.Close()
	}
	if hooks != nil {
		if err := hooks.Shutdown(shut); err != nil {
			a.log.Warn("in-flight webhook requests did not finish in time", "error", err)
			_ = hooks.Close()
		}
	}

	flush, cancelFlush := context.WithTimeout(context.Background(), a.cfg.InflightTimeout)
	defer cancelFlush()
	if err := a.journal.Flush(flush); err != nil {
		a.log.Warn("summary flush at shutdown failed", "error", err)
	}
	a.journal.Close()

	stopElection()
	<-electDone
	ctx, cancelProbes := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelProbes()
	_ = probes.Shutdown(ctx)
	a.life.Set(PhaseStopped)
	return nil
}
