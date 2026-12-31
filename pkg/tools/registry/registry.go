// Package registry is kaddie-tools' source registry (kaddie-tools tab §4.4,
// §6.5, §8, §9, §14.2): it builds one runtime per configured source, turns
// what each source serves into catalog entries, and keeps the catalog
// current as the config, the credentials and the sources' tool lists change.
//
// # Source types
//
// A source type (http, mcp, git) plugs in as a Factory, keyed by
// config.SourceType in a Factories map. A Factory gets an Env (the source's
// config, a Sender that sends its requests with its credential, a logger and
// the metrics) and returns a Source. A Source reports its tools as plain data
// in a Listing: each Tool's source-local name, description, effective input schema and
// handler, plus the tools (or, with an empty Tool name, the whole source) it
// could not serve and why.
//
// The registry does everything the types share:
//   - the wire name (catalog.WireName) and display name (catalog.DisplayName);
//   - §9.3's leading description line and 2 KiB cut (catalog.ExternalDescription);
//   - §9.4's schema check (schema.CompileExternal): a failing tool is
//     unavailable with SchemaInvalid, never the whole source;
//   - a wire name that breaks §9.2 or repeats one already in the catalog:
//     that tool is unavailable with NameInvalid;
//   - each entry's Timeout, MaxResultBytes and MaxArgumentBytes from the
//     source's limits, and Deferred for mcp;
//   - wrapping each handler: the source must be available (else
//     SourceUnavailable with the reason in details.reason), then the source's
//     limiter (§10.3), and the result carries no attribution (D22);
//   - the definition hash and, for a Listing with LiveDefinitions, the
//     logged and counted definition changes (D20);
//   - the §6.5 log lines and the source and tool gauges.
//
// # OAuth 2
//
// For auth type oauth2 the registry also builds the source's oauth.Tokens,
// with its own egress client pinned to the token endpoint and given the
// source's CA and client certificate, and runs it beside the Source. A source
// that has never had a token is unavailable with TokenRequestFailed. Once it
// has had one, a failed request leaves its tools in the catalog: the source
// counts as down and its calls fail with SourceUnavailable
// (TokenRequestFailed), which takes precedence over Unreachable.
//
// A Source calls the changed func Run gives it after it re-lists; the
// registry then rebuilds the catalog and logs that source's lines.
//
// # Catalog order
//
// Built-ins in code order, then sources in config order. A source's tools
// keep its order: non-deferred ones go to tools, deferred (mcp) ones to
// deferred. Each available deferred source gets a summary in sources. Every
// unserved source or tool is in unavailable. The Store is replaced on every
// change.
//
// # Reload
//
// Run polls the config file every 5 s by content hash, since the kubelet
// swaps a symlink rather than writing the file. A valid change applies at
// once; sources whose config is unchanged keep their runtime, so a session a
// source holds survives. A source whose config is invalid, whose type this
// build lacks or whose type refuses its config serves nothing: it is
// unavailable with ConfigInvalid and its §6.5 line carries the error. A file
// that is invalid outside its sources leaves the previous config in force, is
// logged, and holds kaddie_tools_config_reload_failed at 1 until a valid
// config loads. Credentials and CA bundles are re-read every 30 s. Readiness
// never depends on any of this (D17).
package registry

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sync/atomic"
	"time"

	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	"github.com/kaddieorg/kaddie/pkg/tools/config"
	"github.com/kaddieorg/kaddie/pkg/tools/egress"
	"github.com/kaddieorg/kaddie/pkg/tools/limits"
	"github.com/kaddieorg/kaddie/pkg/tools/oauth"
	"github.com/kaddieorg/kaddie/pkg/tools/result"
	"github.com/kaddieorg/kaddie/pkg/tools/schema"
)

const (
	ReloadInterval     = 5 * time.Second
	CredentialInterval = 30 * time.Second
)

type Options struct {
	// File is the config as loaded at startup; Run polls File.Path, unless
	// it is empty.
	File     *config.File
	Builtins []catalog.Builtin
	Types    Factories
	Log      *slog.Logger
	Metrics  *Metrics
	// NewClient builds each source's egress client; nil means egress.New.
	NewClient func(egress.Config) (*egress.Client, error)
	// ReloadInterval and CredentialInterval default to the constants.
	ReloadInterval     time.Duration
	CredentialInterval time.Duration
	// TokenBackoffMin and TokenBackoffMax default to oauth's constants.
	TokenBackoffMin time.Duration
	TokenBackoffMax time.Duration
}

type Registry struct {
	opts  Options
	store *catalog.Store
	wake  chan struct{}

	// Only the goroutine running Run touches these after New.
	ctx      context.Context
	cfg      *config.Config
	runtimes []*runtime
	seen     [sha256.Size]byte
	// readErr is the last error reading the config file, rejected once.
	readErr string
	series  map[[2]string]bool
	known   map[string][]string
}

type runtime struct {
	index   int
	cfg     config.Source
	key     string
	limiter *limits.Limiter
	creds   *Credentials
	client  *egress.Client
	ca      []byte
	// tokens and tokenClient are set for auth type oauth2.
	tokens      *oauth.Tokens
	tokenClient *egress.Client
	// reason is a fixed catalog-level reason: Disabled, CAInvalid or
	// ConfigInvalid, the last with the error in err.
	reason string
	err    string
	src    Source
	cancel context.CancelFunc
	dirty  atomic.Bool
	// defs and summary are the last listing's, for LiveDefinitions.
	defs    map[string]served
	summary string
}

// New builds the runtimes and the first catalog, and logs the §6.5 lines.
// Nothing runs until Run.
func New(o Options) (*Registry, error) {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Metrics == nil {
		o.Metrics = NewMetrics(nil)
	}
	if o.NewClient == nil {
		o.NewClient = egress.New
	}
	o.ReloadInterval = cmp.Or(o.ReloadInterval, ReloadInterval)
	o.CredentialInterval = cmp.Or(o.CredentialInterval, CredentialInterval)
	r := &Registry{opts: o, wake: make(chan struct{}, 1), series: map[[2]string]bool{}, known: map[string][]string{}}
	rts, _, _ := r.build(o.File.Config, nil)
	r.cfg, r.runtimes, r.seen = o.File.Config, rts, o.File.Hash
	if err := r.rebuild(func(*runtime) bool { return true }); err != nil {
		return nil, err
	}
	return r, nil
}

// Store holds the catalog the server serves.
func (r *Registry) Store() *catalog.Store { return r.store }

// Run starts the sources and keeps the catalog current until ctx ends.
func (r *Registry) Run(ctx context.Context) {
	r.ctx = ctx
	for _, rt := range r.runtimes {
		r.start(rt)
	}
	var reloadC <-chan time.Time
	if r.opts.File.Path != "" {
		reload := time.NewTicker(r.opts.ReloadInterval)
		defer reload.Stop()
		reloadC = reload.C
	}
	creds := time.NewTicker(r.opts.CredentialInterval)
	defer creds.Stop()
	for {
		select {
		case <-ctx.Done():
			for _, rt := range r.runtimes {
				stop(rt)
			}
			return
		case <-reloadC:
			r.reload()
		case <-creds.C:
			r.refresh()
		case <-r.wake:
			r.relisted()
		}
	}
}

func (r *Registry) poke() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *Registry) start(rt *runtime) {
	if rt.src == nil {
		return
	}
	ctx, cancel := context.WithCancel(r.ctx)
	rt.cancel = cancel
	if rt.tokens != nil {
		go rt.tokens.Run(ctx)
	}
	go rt.src.Run(ctx, func() {
		rt.dirty.Store(true)
		r.poke()
	})
}

func stop(rt *runtime) {
	if rt.cancel != nil {
		rt.cancel()
	}
}

// build makes the runtimes of cfg in file order, reusing those of prev whose
// source config is unchanged. created are new, dropped are prev's that cfg
// no longer uses.
func (r *Registry) build(cfg *config.Config, prev []*runtime) (rts, created, dropped []*runtime) {
	byKey := map[string]*runtime{}
	for _, rt := range prev {
		byKey[rt.key] = rt
	}
	for _, s := range cfg.Sources {
		key := runtimeKey(cfg.ClusterDomain, s)
		if old, ok := byKey[key]; ok {
			delete(byKey, key)
			old.index = s.Index
			rts = append(rts, old)
			continue
		}
		rt := r.newRuntime(s, cfg.ClusterDomain)
		rts = append(rts, rt)
		created = append(created, rt)
	}
	for _, inv := range cfg.Invalid {
		rts = append(rts, invalid(inv.Index, inv.Name, inv.Type, inv.Err))
	}
	slices.SortFunc(rts, func(a, b *runtime) int { return a.index - b.index })
	for _, rt := range prev {
		if _, unused := byKey[rt.key]; unused {
			dropped = append(dropped, rt)
		}
	}
	return rts, created, dropped
}

// invalid is the runtime of a source that serves nothing because of err.
func invalid(index int, name string, sourceType config.SourceType, err error) *runtime {
	return &runtime{index: index, cfg: config.Source{Index: index, Name: name, Type: sourceType}, reason: api.AvailConfigInvalid, err: err.Error()}
}

// runtimeKey is equal for two sources exactly when their runtimes would be.
func runtimeKey(clusterDomain string, s config.Source) string {
	var u string
	if s.URL != nil {
		u = s.URL.String()
	}
	b, _ := json.Marshal(struct {
		ClusterDomain, URL string
		Source             config.Source
	}{clusterDomain, u, s})
	return string(b)
}

func (r *Registry) newRuntime(s config.Source, clusterDomain string) *runtime {
	rt := &runtime{index: s.Index, cfg: s, key: runtimeKey(clusterDomain, s), limiter: limits.New(s.Limits.MaxConcurrent, s.Limits.CallsPerMinute)}
	factory := r.opts.Types[s.Type]
	switch {
	case !s.Enabled:
		rt.reason = api.AvailDisabled
		return rt
	case factory == nil:
		return misconfigured(rt, &config.Error{Path: fmt.Sprintf("sources[%d].type", s.Index), Problem: fmt.Sprintf("source type %s is not built into this kaddie-tools", s.Type)})
	}
	rt.creds = newCredentials(s)
	var sender *Sender
	if s.URL != nil {
		var err *config.Error
		if sender, err = r.connect(rt, clusterDomain); err != nil {
			return misconfigured(rt, err)
		}
		if rt.reason != "" {
			return rt
		}
	}
	src, err := factory(Env{
		Config: s, HTTP: sender, Metrics: r.opts.Metrics,
		Log: r.opts.Log.With("source", s.Name),
	})
	if err != nil {
		return misconfigured(rt, &config.Error{Path: fmt.Sprintf("sources[%d]", s.Index), Problem: err.Error()})
	}
	rt.src = src
	return rt
}

// connect builds rt's clients and the Sender that uses them. A CA bundle that
// can't be used sets rt.reason instead.
func (r *Registry) connect(rt *runtime, clusterDomain string) (*Sender, *config.Error) {
	s := rt.cfg
	if s.TLS.CAFile != "" {
		ca, err := os.ReadFile(s.TLS.CAFile)
		if err != nil {
			rt.reason = api.AvailCAInvalid
			return nil, nil
		}
		rt.ca = ca
	}
	ecfg := egress.Config{URL: s.URL, ClusterDomain: clusterDomain, CA: rt.ca, OnRefused: OnRefused(r.opts.Log, r.opts.Metrics, s.Name)}
	if s.TLS.ClientCertDir != "" {
		ecfg.ClientCert = rt.creds.ClientCert
	}
	client, err := r.opts.NewClient(ecfg)
	if errors.Is(err, egress.ErrCAInvalid) {
		rt.reason = api.AvailCAInvalid
		return nil, nil
	}
	if err != nil {
		return nil, &config.Error{Path: fmt.Sprintf("sources[%d].url", s.Index), Problem: err.Error()}
	}
	sender := &Sender{source: s.Name, client: client, creds: rt.creds}
	if o := s.Auth.OAuth2; o != nil {
		// The source's CA was accepted above, so this fails only for the URL.
		ecfg.URL, ecfg.OnRefused = o.TokenURL, r.onTokenRefused(s.Name)
		if rt.tokenClient, err = r.opts.NewClient(ecfg); err != nil {
			return nil, &config.Error{Path: fmt.Sprintf("sources[%d].auth.oauth2.tokenUrl", s.Index), Problem: err.Error()}
		}
		rt.tokens = oauth.New(oauth.Config{
			Client: rt.tokenClient, URL: o.TokenURL, Scopes: o.Scopes, Audience: o.Audience,
			InBody: o.ClientAuth == config.ClientAuthPost, Timeout: s.Limits.Timeout,
			Credential: rt.creds.client, Report: r.tokenReport(rt),
			BackoffMin: r.opts.TokenBackoffMin, BackoffMax: r.opts.TokenBackoffMax,
		})
		sender.tokens = rt.tokens
	}
	rt.client = client
	return sender, nil
}

// misconfigured makes rt serve nothing because of err, keeping its key so an
// unchanged config doesn't rebuild it.
func misconfigured(rt *runtime, err error) *runtime {
	bad := invalid(rt.index, rt.cfg.Name, rt.cfg.Type, err)
	bad.cfg, bad.key = rt.cfg, rt.key
	bad.cfg.Enabled = false
	return bad
}

type inCallKey struct{}

// OnRefused is the egress.Config.OnRefused of a source's client. It logs and
// counts a dial-time refusal, except that the one a call returns as its
// Destination error is counted by the server.
func OnRefused(log *slog.Logger, m *Metrics, source string) func(context.Context, string, bool) {
	return func(ctx context.Context, addr string, returned bool) {
		log.Warn("destination refused", "source", source, "address", addr)
		if (!returned || ctx.Value(inCallKey{}) == nil) && m.Rejected != nil {
			m.Rejected.WithLabelValues(source, api.ReasonDestination).Inc()
		}
	}
}

// onTokenRefused logs and counts a dial-time refusal at a token endpoint. A
// call never returns it as its own error, so it is counted here.
func (r *Registry) onTokenRefused(source string) func(context.Context, string, bool) {
	return func(_ context.Context, addr string, _ bool) {
		r.opts.Log.Warn("destination refused", "source", source, "address", addr)
		if r.opts.Metrics.Rejected != nil {
			r.opts.Metrics.Rejected.WithLabelValues(source, api.ReasonDestination).Inc()
		}
	}
}

// tokenReport counts and logs each token request of rt, rebuilds the catalog
// and gauges when its state changed, and wakes a Waker when a token arrives
// after a failure. With no failure before it, the source is waiting on that
// same request, so it needs no wake.
func (r *Registry) tokenReport(rt *runtime) func(oauth.Event) {
	return func(e oauth.Event) {
		name := rt.cfg.Name
		r.opts.Metrics.TokenRefresh.WithLabelValues(name, string(e.Outcome)).Inc()
		if e.Outcome != oauth.OutcomeSuccess {
			r.opts.Log.Warn("token request failed", "source", name, "outcome", string(e.Outcome),
				"status", e.Status, "errorCode", e.Code, "cause", e.Cause)
		}
		if !e.Changed {
			return
		}
		rt.dirty.Store(true)
		r.poke()
		if w, ok := rt.src.(Waker); ok && e.Recovered {
			w.Wake()
		}
	}
}

// tokenFailed reports whether rt's last token request failed.
func (rt *runtime) tokenFailed() bool { return rt.tokens != nil && rt.tokens.State().Failed() }

// up reports whether rt's source answers and, with oauth2, its token endpoint.
func (rt *runtime) up() bool { return rt.src.Up() && !rt.tokenFailed() }

// wrap is §10.2 steps 4 and 6 around a source's handler.
func (rt *runtime) wrap(h catalog.Handler) catalog.Handler {
	return func(ctx context.Context, c catalog.Call) (catalog.Result, error) {
		reason := rt.creds.Reason()
		if reason == "" && rt.tokenFailed() {
			return catalog.Result{}, tokenUnavailable(rt.cfg.Name)
		}
		if reason == "" && !rt.src.Up() {
			reason = api.AvailUnreachable
		}
		if reason != "" {
			return catalog.Result{}, sourceUnavailable(rt.cfg.Name, reason)
		}
		release, e := rt.limiter.Acquire(ctx)
		if e != nil {
			return catalog.Result{}, e
		}
		defer release()
		res, err := h(context.WithValue(ctx, inCallKey{}, true), c)
		res.Attribution = api.Attribution{Namespaces: []string{}, Objects: []session.ObjectRef{}}
		return res, err
	}
}

func (r *Registry) reload() {
	path := r.opts.File.Path
	data, err := os.ReadFile(path) //nolint:gosec // G304: the path is the --config flag, set by the operator.
	if err != nil {
		r.seen = [sha256.Size]byte{}
		if err.Error() != r.readErr {
			r.readErr = err.Error()
			r.reject(err)
		}
		return
	}
	r.readErr = ""
	h := sha256.Sum256(data)
	if h == r.seen {
		return
	}
	r.seen = h
	cfg, err := config.Parse(data)
	if err != nil {
		r.reject(err)
		return
	}
	rts, created, dropped := r.build(cfg, r.runtimes)
	prev := r.cfg
	r.cfg, r.runtimes = cfg, rts
	for _, rt := range dropped {
		stop(rt)
	}
	for _, rt := range created {
		r.start(rt)
	}
	if prev.Proposals != cfg.Proposals {
		r.opts.Log.Warn("config proposals takes effect at the next restart", "file", path)
	}
	if err := r.rebuild(func(*runtime) bool { return true }); err != nil {
		r.opts.Log.Error("tools catalog not rebuilt", "error", err.Error())
	}
	r.opts.Metrics.ConfigReloads.WithLabelValues(ReloadApplied).Inc()
	r.opts.Metrics.ConfigReloadFailed.Set(0)
	r.opts.Log.Info("config reloaded", "file", path, "sources", len(cfg.Sources), "invalid", len(cfg.Invalid))
}

func (r *Registry) reject(err error) {
	r.opts.Metrics.ConfigReloads.WithLabelValues(ReloadRejected).Inc()
	r.opts.Metrics.ConfigReloadFailed.Set(1)
	r.opts.Log.Error("config reload rejected: the previous config stays in force", "file", r.opts.File.Path, "error", err.Error())
}

// refresh re-reads every source's credential and CA bundle. A changed CA
// rebuilds the source's runtime; a changed availability rebuilds the catalog;
// a credential that comes back wakes a Waker.
func (r *Registry) refresh() {
	changed := false
	for i, rt := range r.runtimes {
		if rt.cfg.Enabled && rt.cfg.TLS.CAFile != "" {
			ca, _ := os.ReadFile(rt.cfg.TLS.CAFile)
			if !bytes.Equal(ca, rt.ca) {
				nrt := r.newRuntime(rt.cfg, r.cfg.ClusterDomain)
				stop(rt)
				r.runtimes[i] = nrt
				r.start(nrt)
				nrt.dirty.Store(true)
				changed = true
				continue
			}
		}
		if rt.creds == nil {
			continue
		}
		reasonChanged, certChanged := rt.creds.refresh()
		if certChanged {
			for _, c := range []*egress.Client{rt.client, rt.tokenClient} {
				if c != nil {
					c.CloseIdleConnections()
				}
			}
		}
		if rt.tokens != nil {
			rt.tokens.Check()
			if (reasonChanged || certChanged) && rt.creds.Reason() == "" {
				rt.tokens.Retry()
			}
		}
		if reasonChanged {
			rt.dirty.Store(true)
			changed = true
		}
		if w, ok := rt.src.(Waker); ok && (reasonChanged || certChanged) && rt.creds.Reason() == "" {
			w.Wake()
		}
	}
	if changed {
		r.relisted()
	}
}

// relisted rebuilds the catalog and logs the lines of each source that
// changed since the last rebuild.
func (r *Registry) relisted() {
	dirty := map[*runtime]bool{}
	for _, rt := range r.runtimes {
		if rt.dirty.Swap(false) {
			dirty[rt] = true
		}
	}
	if err := r.rebuild(func(rt *runtime) bool { return dirty[rt] }); err != nil {
		r.opts.Log.Error("tools catalog not rebuilt", "error", err.Error())
	}
}

// view is one source as a rebuild found it.
type view struct {
	rt          *runtime
	reason      string
	listing     Listing
	tools       []served
	overridden  map[string]bool
	unavailable []Unavailable
	detail      map[string]string
	cut         []string
}

// rebuild makes the catalog from the built-ins and every runtime, replaces
// the store, sets the gauges, and logs definition changes and the §6.5 lines
// of the sources logged selects.
func (r *Registry) rebuild(logged func(*runtime) bool) error {
	d := r.cfg.Defaults
	entries := make([]catalog.Builtin, 0, len(r.opts.Builtins))
	taken := map[string]bool{}
	for _, b := range r.opts.Builtins {
		b.Timeout = cmp.Or(b.Timeout, d.Timeout)
		b.MaxResultBytes = cmp.Or(b.MaxResultBytes, d.MaxResultBytes)
		b.MaxArgumentBytes = cmp.Or(b.MaxArgumentBytes, d.MaxArgumentBytes)
		entries = append(entries, b)
		taken[b.Def.WireName] = true
	}
	var summaries []api.SourceSummary
	var unavailable []api.Unavailable
	views := make([]view, 0, len(r.runtimes))
	for _, rt := range r.runtimes {
		v, tools := r.view(rt, taken)
		entries = append(entries, tools...)
		if v.reason != "" {
			down := api.Unavailable{Source: rt.cfg.Name, Reason: v.reason}
			if rt.cfg.Type != config.TypeGit {
				down.Type = string(rt.cfg.Type)
			}
			unavailable = append(unavailable, down)
		} else if rt.cfg.Type == config.TypeMCP {
			summaries = append(summaries, api.SourceSummary{Name: rt.cfg.Name, Summary: v.listing.Summary})
		}
		for _, u := range v.unavailable {
			unavailable = append(unavailable, api.Unavailable{Source: rt.cfg.Name, Tool: u.Tool, Reason: u.Reason})
		}
		views = append(views, v)
	}
	cat, err := catalog.New(entries, summaries, unavailable)
	if err != nil {
		return err
	}
	if r.store == nil {
		r.store = catalog.NewStore(cat)
	} else {
		r.store.Replace(cat)
	}
	r.observe(views, logged)
	return nil
}

func (r *Registry) view(rt *runtime, taken map[string]bool) (view, []catalog.Builtin) {
	v := view{rt: rt, reason: rt.reason, overridden: map[string]bool{}, detail: map[string]string{}}
	if v.reason == "" {
		v.reason = rt.creds.Reason()
	}
	if v.reason == "" && rt.tokens != nil && !rt.tokens.State().Issued() {
		v.reason = api.AvailTokenRequestFailed
	}
	if v.reason != "" {
		return v, nil
	}
	v.listing = rt.src.List()
	for _, u := range v.listing.Unavailable {
		if u.Tool == "" {
			v.reason = u.Reason
			if rt.tokenFailed() {
				v.reason = api.AvailTokenRequestFailed
			}
			return v, nil
		}
	}
	refuse := func(tool, reason, detail string) {
		tool = result.Cut(tool, catalog.MaxNameBytes)
		v.unavailable = append(v.unavailable, Unavailable{Tool: tool, Reason: reason})
		if detail != "" {
			v.detail[tool] = detail
		}
	}
	for _, u := range v.listing.Unavailable {
		refuse(u.Tool, u.Reason, "")
	}
	name, lim := rt.cfg.Name, rt.cfg.Limits
	var out []catalog.Builtin
	for _, t := range v.listing.Tools {
		wire := catalog.WireName(name, t.Name)
		if !catalog.WireNamePattern.MatchString(wire) || taken[wire] {
			refuse(t.Name, api.AvailNameInvalid, result.Cut(fmt.Sprintf("the wire name %s is over 64 characters or already taken", wire), 256))
			continue
		}
		if _, err := schema.CompileExternal(t.InputSchema); err != nil {
			refuse(t.Name, api.AvailSchemaInvalid, err.Error())
			continue
		}
		taken[wire] = true
		desc, cut := catalog.ExternalDescription(name, t.Description)
		display := catalog.DisplayName(name, t.Name)
		if cut {
			v.cut = append(v.cut, display)
		}
		s := served{display: display, wire: wire, description: desc, schema: t.InputSchema, hash: definitionHash(wire, desc, t.InputSchema)}
		v.tools = append(v.tools, s)
		if t.Overridden {
			v.overridden[wire] = true
		}
		out = append(out, catalog.Builtin{
			Def: api.ToolDef{
				WireName: wire, DisplayName: display, Source: name, Kind: api.KindExternal,
				Description: desc, InputSchema: t.InputSchema,
			},
			Handle:           rt.wrap(t.Handle),
			MaxArgumentBytes: lim.MaxArgumentBytes,
			Timeout:          lim.Timeout,
			MaxResultBytes:   lim.MaxResultBytes,
			Deferred:         rt.cfg.Type == config.TypeMCP,
		})
	}
	return v, out
}

// observe sets the gauges, logs definition changes, and logs the §6.5 lines
// of the sources logged selects.
func (r *Registry) observe(views []view, logged func(*runtime) bool) {
	m := r.opts.Metrics
	series := map[[2]string]bool{}
	sources := map[string]bool{}
	for _, v := range views {
		name := v.rt.cfg.Name
		sources[name] = true
		up := 0.0
		if v.reason == "" && v.rt.up() {
			up = 1
		}
		m.SourceUp.WithLabelValues(name).Set(up)

		var known []string
		set := func(tool string, val float64) {
			series[[2]string{name, tool}] = true
			m.ToolAvailable.WithLabelValues(name, tool).Set(val)
			known = append(known, tool)
		}
		if v.reason != "" {
			for _, tool := range r.known[name] {
				set(tool, 0)
			}
		}
		for _, t := range v.tools {
			set(t.display, 1)
		}
		for _, u := range v.unavailable {
			set(catalog.DisplayName(name, u.Tool), 0)
		}
		r.known[name] = known

		if v.reason == "" && v.listing.LiveDefinitions {
			r.definitionChanges(v)
		}
		if logged(v.rt) {
			r.logLines(v)
		}
	}
	for s := range r.series {
		if !series[s] {
			m.ToolAvailable.DeleteLabelValues(s[0], s[1])
		}
	}
	r.series = series
	for name := range r.known {
		if !sources[name] {
			delete(r.known, name)
			m.SourceUp.DeleteLabelValues(name)
		}
	}
}

func (r *Registry) definitionChanges(v view) {
	rt := v.rt
	defs := make(map[string]served, len(v.tools))
	for _, t := range v.tools {
		defs[t.wire] = t
		old, had := rt.defs[t.wire]
		if !had || old.hash == t.hash {
			continue
		}
		r.opts.Metrics.DefinitionChanged.WithLabelValues(rt.cfg.Name, t.display).Inc()
		r.opts.Log.Warn("tool definition changed", "source", rt.cfg.Name, "tool", t.display, "wire", t.wire,
			"oldHash", old.hash, "newHash", t.hash, "diff", definitionDiff(old, t))
	}
	rt.defs = defs
	if rt.summary != "" && rt.summary != v.listing.Summary {
		r.opts.Log.Warn("source summary changed", "source", rt.cfg.Name, "old", rt.summary, "new", v.listing.Summary)
	}
	rt.summary = v.listing.Summary
}

// logLines are §6.5's lines for one source: the source, then each served
// http tool and each overridden mcp tool, then each unavailable tool.
func (r *Registry) logLines(v view) {
	log, rt := r.opts.Log, v.rt
	name, typ := rt.cfg.Name, string(rt.cfg.Type)
	if v.reason != "" {
		attrs := []any{"source", name, "type", typ, "reason", v.reason}
		if rt.err != "" {
			attrs = append(attrs, "error", rt.err)
		}
		log.Warn("source unavailable", attrs...)
		return
	}
	deferred := rt.cfg.Type == config.TypeMCP
	attrs := []any{"source", name, "type", typ, "up", rt.up()}
	if v.listing.Protocol != "" {
		attrs = append(attrs, "protocol", v.listing.Protocol)
	}
	if deferred {
		offered := len(v.tools)
		for _, u := range v.unavailable {
			if u.Reason != api.AvailToolNotOffered {
				offered++
			}
		}
		attrs = append(attrs, "offered", offered, "indexed", len(v.tools), "overrides", len(rt.cfg.Tools))
	} else {
		attrs = append(attrs, "tools", len(v.tools))
	}
	log.Info("source ready", attrs...)
	overlaid := map[string][]string{}
	for _, t := range v.listing.Tools {
		overlaid[catalog.WireName(name, t.Name)] = t.Overlaid
	}
	for _, t := range v.tools {
		msg := "tool available"
		if v.overridden[t.wire] {
			msg = "tool overridden"
		} else if deferred {
			continue
		}
		log.Info(msg, "tool", t.display, "wire", t.wire, "params", params(t.schema, overlaid[t.wire]), "definitionHash", t.hash)
	}
	for _, d := range v.cut {
		log.Info("tool description cut", "tool", d, "maxBytes", catalog.MaxDescriptionBytes)
	}
	for _, u := range v.unavailable {
		attrs := []any{"tool", catalog.DisplayName(name, u.Tool), "reason", u.Reason}
		if d := v.detail[u.Tool]; d != "" {
			attrs = append(attrs, "error", d)
		}
		log.Warn("tool unavailable", attrs...)
	}
}
