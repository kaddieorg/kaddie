package discovery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/discovery"

	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

// DefaultInterval is how often the snapshot is rebuilt (§12.1).
const DefaultInterval = 60 * time.Second

const (
	retryInterval      = 2 * time.Second
	defaultConcurrency = 8
)

type Discoverer interface {
	ServerGroupsAndResources() ([]*metav1.APIGroup, []*metav1.APIResourceList, error)
}

type ReadProposals interface {
	OpenReadProposals() []proposal.ReadType
}

type Config struct {
	Discovery Discoverer
	Reviewer  Reviewer
	// Proposals may be nil: no type is then read-proposed.
	Proposals ReadProposals
	// Interval defaults to DefaultInterval.
	Interval time.Duration
	// Concurrency bounds the access reviews in flight; default 8.
	Concurrency int
	Log         *slog.Logger
}

// Snapshot is the types of one rebuild, sorted by group (core first) and
// resource.
type Snapshot struct {
	Types   []Type
	BuiltAt time.Time
}

type Service struct {
	cfg Config
	log *slog.Logger

	build   sync.Mutex
	mu      sync.RWMutex
	snap    *Snapshot
	trigger chan struct{}
}

func New(cfg Config) *Service {
	if cfg.Interval <= 0 {
		cfg.Interval = DefaultInterval
	}
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = defaultConcurrency
	}
	log := cfg.Log
	if log == nil {
		log = slog.Default()
	}
	return &Service{cfg: cfg, log: log, trigger: make(chan struct{}, 1)}
}

// Run builds the first snapshot, retrying until it succeeds, then rebuilds it
// every Interval and whenever Trigger is called, until ctx ends.
func (s *Service) Run(ctx context.Context) {
	wait := time.Duration(0)
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		case <-s.trigger:
		}
		if err := s.Refresh(ctx); err != nil && ctx.Err() == nil {
			s.log.Warn("discovery snapshot not rebuilt", "error", err.Error())
			wait = retryInterval
			continue
		}
		wait = s.cfg.Interval
	}
}

func (s *Service) Trigger() {
	select {
	case s.trigger <- struct{}{}:
	default:
	}
}

func (s *Service) Ready() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snap != nil
}

// Snapshot returns the current snapshot, or nil before the first.
func (s *Service) Snapshot() *Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snap
}

// Refresh rebuilds the snapshot now. On an error the previous snapshot stays.
func (s *Service) Refresh(ctx context.Context) error {
	s.build.Lock()
	defer s.build.Unlock()
	types, err := s.discover()
	if err != nil {
		return err
	}
	if err := s.review(ctx, types); err != nil {
		return err
	}
	snap := &Snapshot{Types: types, BuiltAt: time.Now()}
	s.mu.Lock()
	changed := s.snap == nil || !slices.EqualFunc(s.snap.Types, types, equalTypes)
	s.snap = snap
	s.mu.Unlock()
	if changed {
		s.log.Info("discovery snapshot rebuilt", "types", len(types), "readable", countStatus(types, Readable))
	}
	return nil
}

func equalTypes(a, b Type) bool {
	return a.Group == b.Group && a.Version == b.Version && a.Resource == b.Resource && a.Kind == b.Kind &&
		a.Namespaced == b.Namespaced && a.Status == b.Status
}

func countStatus(types []Type, st Status) int {
	n := 0
	for _, t := range types {
		if t.Status == st {
			n++
		}
	}
	return n
}

func (s *Service) discover() ([]Type, error) {
	groups, lists, err := s.cfg.Discovery.ServerGroupsAndResources()
	var failed map[string]bool
	if err != nil {
		var gf *discovery.ErrGroupDiscoveryFailed
		if !errors.As(err, &gf) {
			return nil, fmt.Errorf("API discovery: %w", err)
		}
		failed = map[string]bool{}
		for gv := range gf.Groups {
			failed[gv.Group] = true
		}
	}
	preferred := map[string]string{}
	for _, g := range groups {
		preferred[g.Name] = g.PreferredVersion.Version
	}
	type key struct{ group, resource string }
	byKey := map[key]*Type{}
	for _, l := range lists {
		gv, perr := parseGV(l.GroupVersion)
		if perr != nil {
			continue
		}
		for _, r := range l.APIResources {
			if strings.Contains(r.Name, "/") || !slices.Contains(r.Verbs, "list") {
				continue
			}
			k := key{gv.group, r.Name}
			t, seen := byKey[k]
			if !seen {
				t = &Type{Group: gv.group, Version: gv.version, Resource: r.Name, Kind: r.Kind, Namespaced: r.Namespaced, ShortNames: r.ShortNames}
				byKey[k] = t
			}
			if !slices.Contains(t.Versions, gv.version) {
				t.Versions = append(t.Versions, gv.version)
			}
			if gv.version == preferred[gv.group] {
				t.Version, t.Kind, t.Namespaced, t.ShortNames = gv.version, r.Kind, r.Namespaced, r.ShortNames
			}
		}
	}
	out := make([]Type, 0, len(byKey))
	for _, t := range byKey {
		if i := slices.Index(t.Versions, t.Version); i > 0 {
			t.Versions = slices.Insert(slices.Delete(t.Versions, i, i+1), 0, t.Version)
		}
		out = append(out, *t)
	}
	if prev := s.Snapshot(); prev != nil && len(failed) > 0 {
		have := map[key]bool{}
		for _, t := range out {
			have[key{t.Group, t.Resource}] = true
		}
		for _, t := range prev.Types {
			if failed[t.Group] && !have[key{t.Group, t.Resource}] {
				out = append(out, t)
			}
		}
	}
	sortTypes(out)
	return out, nil
}

type groupVersion struct{ group, version string }

func parseGV(s string) (groupVersion, error) {
	if s == "" {
		return groupVersion{}, errors.New("empty group version")
	}
	group, version, found := strings.Cut(s, "/")
	if !found {
		return groupVersion{version: s}, nil
	}
	return groupVersion{group: group, version: version}, nil
}

func sortTypes(ts []Type) {
	sort.Slice(ts, func(i, j int) bool {
		if ts[i].Group != ts[j].Group {
			return ts[i].Group < ts[j].Group
		}
		return ts[i].Resource < ts[j].Resource
	})
}

// canList is whether the agent may read a type. kaddie-tools' own identity
// can list kaddie.org resources the agent must not (its role holds sreconfigs),
// and base §5.4 lets kaddie-agent-read alone decide, so the read-role rule
// comes first and the API server only answers for what it allows.
func (s *Service) canList(ctx context.Context, group, resource string) (bool, error) {
	if !proposal.ReadableResource(group, resource) {
		return false, nil
	}
	return s.cfg.Reviewer.CanList(ctx, group, resource)
}

func (s *Service) review(ctx context.Context, types []Type) error {
	var proposed map[proposal.ReadType]bool
	if s.cfg.Proposals != nil {
		proposed = map[proposal.ReadType]bool{}
		for _, r := range s.cfg.Proposals.OpenReadProposals() {
			proposed[r] = true
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg       sync.WaitGroup
		once     sync.Once
		firstErr error
		slots    = make(chan struct{}, s.cfg.Concurrency)
	)
	for i := range types {
		slots <- struct{}{}
		wg.Add(1)
		go func(t *Type) {
			defer func() { <-slots; wg.Done() }()
			ok, err := s.canList(ctx, t.Group, t.Resource)
			if err != nil {
				once.Do(func() { firstErr = fmt.Errorf("access review of %s: %w", t.Ref(), err); cancel() })
				return
			}
			switch {
			case ok:
				t.Status = Readable
			case proposed[proposal.ReadType{Group: t.Group, Resource: t.Resource}]:
				t.Status = ReadProposed
			default:
				t.Status = TypeOnly
			}
		}(&types[i])
	}
	wg.Wait()
	return firstErr
}

// Lookup finds the type a kind argument names (design L13): kind is a Kind or
// a plural resource name, any case; group, when non-nil, narrows it. An
// unknown or ambiguous kind is an InvalidArguments error listing candidates.
func (s *Service) Lookup(kind string, group *string) (Type, error) {
	snap := s.Snapshot()
	if snap == nil {
		return Type{}, api.NewError(api.ReasonInternal, "API discovery has not finished yet")
	}
	var found []Type
	for _, t := range snap.Types {
		if group != nil && t.Group != *group {
			continue
		}
		if matchesKind(t, kind) {
			found = append(found, t)
		}
	}
	if len(found) > 1 {
		var exact []Type
		for _, t := range found {
			if strings.EqualFold(t.Kind, kind) {
				exact = append(exact, t)
			}
		}
		if len(exact) == 1 {
			found = exact
		}
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return Type{}, api.NewError(api.ReasonInvalidArguments,
			fmt.Sprintf("no API type matches kind %q%s. list_api_resources shows every type.", kind, inGroup(group)))
	}
	refs := make([]string, len(found))
	for i, t := range found {
		refs[i] = t.Ref()
	}
	return Type{}, api.NewError(api.ReasonInvalidArguments,
		fmt.Sprintf("kind %q is ambiguous: it matches %s. Pass group to choose one.", kind, strings.Join(refs, ", ")))
}

func inGroup(g *string) string {
	if g == nil {
		return ""
	}
	if *g == "" {
		return " in the core group"
	}
	return fmt.Sprintf(" in group %q", *g)
}

// ResolveReadable is Lookup for a read of instances. A type that isn't
// readable is checked once more against the API server, so a rule that landed
// since the last rebuild counts at once. Still unreadable: a Forbidden error
// that says why.
func (s *Service) ResolveReadable(ctx context.Context, kind string, group *string) (Type, error) {
	t, err := s.Lookup(kind, group)
	if err != nil {
		return Type{}, err
	}
	if t.Status == Readable {
		return t, nil
	}
	if ok, rerr := s.canList(ctx, t.Group, t.Resource); rerr == nil && ok {
		t.Status = Readable
		s.setStatus(t, Readable)
		return t, nil
	}
	e := api.NewError(api.ReasonForbidden, forbiddenMessage(t))
	e.Resource = t.Ref()
	return Type{}, e
}

func forbiddenMessage(t Type) string {
	switch t.Status {
	case ReadProposed:
		return fmt.Sprintf("%s is read-proposed: a read proposal for it is open and no human has executed it, so its instances can't be read yet. Its type is still described by describe_type.", t.Ref())
	default:
		return fmt.Sprintf("%s is type-only: the agent's read role doesn't cover it, so its instances can't be read. A human adds it to the role (propose_read asks for that). Its type is still described by describe_type.", t.Ref())
	}
}

// Denied records that the API server refused a read of t, so the snapshot
// stops calling it readable before the next rebuild, and asks for one.
func (s *Service) Denied(t Type) {
	s.setStatus(t, TypeOnly)
	s.Trigger()
}

func (s *Service) setStatus(t Type, st Status) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.snap == nil {
		return
	}
	next := &Snapshot{Types: slices.Clone(s.snap.Types), BuiltAt: s.snap.BuiltAt}
	for i := range next.Types {
		if next.Types[i].Group == t.Group && next.Types[i].Resource == t.Resource {
			next.Types[i].Status = st
		}
	}
	s.snap = next
}

func (s *Service) ResourceOf(group, kind string) (string, bool) {
	snap := s.Snapshot()
	if snap == nil {
		return "", false
	}
	for _, t := range snap.Types {
		if t.Group == group && t.Kind == kind {
			return t.Resource, true
		}
	}
	return "", false
}
