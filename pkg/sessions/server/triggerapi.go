package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/authn"
	"github.com/kaddieorg/kaddie/pkg/sessions/journal"
	"github.com/kaddieorg/kaddie/pkg/sessions/triggers"
	"github.com/kaddieorg/kaddie/pkg/trigger"
)

// TriggerInstances is the evaluator as the read routes see it.
type TriggerInstances interface {
	Rows(ctx context.Context, q triggers.Query) ([]triggers.Row, error)
	Lookup(ctx context.Context, id string) (triggers.Row, bool, error)
	Document(ctx context.Context, r triggers.Row) (trigger.Instance, bool, error)
}

type triggerAPI struct{ s *Server }

func init() { registerRoutes((*Server).triggerRoutes) }

func (s *Server) triggerRoutes() []Route {
	a := &triggerAPI{s: s}
	allow := func(ctx context.Context, p authn.Principal, _ *http.Request) error {
		return a.s.Authz.Allow(ctx, *p.Human, "get")
	}
	return []Route{
		{Method: "GET", Path: "/v1/trigger-instances", Op: "ListTriggerInstances", Class: authn.RouteHuman, Authorize: allow, Handle: a.list},
		{Method: "GET", Path: "/v1/trigger-instances/{id}", Op: "GetTriggerInstance", Class: authn.RouteHuman, Authorize: allow, Handle: a.get},
	}
}

// readable is the rest of Session Store §9.3 for one instance: get on its
// sretrigger, then visibility on its subject's namespace, cluster-wide for
// a webhook, a schedule and a cluster-scoped subject.
func (a *triggerAPI) readable(ctx context.Context, p authn.Principal, r triggers.Row) error {
	if err := a.s.Authz.AllowTrigger(ctx, *p.Human, r.Trigger); err != nil {
		return err
	}
	var namespaces []string
	if r.Namespace != "" {
		namespaces = []string{r.Namespace}
	}
	return a.s.Authz.Visible(ctx, *p.Human, r.ID, namespaces, r.Namespace == "")
}

type triggerPageToken struct {
	Firing    bool       `json:"f"`
	LastFired *time.Time `json:"t,omitempty"`
	ID        string     `json:"i"`
	Query     string     `json:"q"`
}

type triggerList struct {
	Instances     []trigger.Instance `json:"instances"`
	NextPageToken string             `json:"nextPageToken,omitempty"`
}

func (a *triggerAPI) list(w http.ResponseWriter, r *http.Request, p authn.Principal) error {
	if a.s.Triggers == nil {
		return journal.ErrNotFound
	}
	q, size, after, fp, err := a.parse(r.URL.Query())
	if err != nil {
		return err
	}
	rows, err := a.s.Triggers.Rows(r.Context(), q)
	if err != nil {
		return err
	}
	if after != nil {
		cur := triggers.Row{ID: after.ID, Firing: after.Firing, LastFired: after.LastFired}
		rows = rows[firstAfter(rows, cur):]
	}
	ctx, reviews := authn.CountReviews(r.Context())
	maxReviews := a.s.Read.withDefaults().MaxAccessReviews
	out := triggerList{Instances: []trigger.Instance{}}
	var last *triggers.Row
	for i := range rows {
		row := rows[i]
		if len(out.Instances) == size {
			if last != nil {
				out.NextPageToken = encodeTriggerToken(*last, fp)
			}
			break
		}
		if reviews() >= maxReviews {
			if i > 0 {
				out.NextPageToken = encodeTriggerToken(rows[i-1], fp)
			}
			break
		}
		switch err := a.readable(ctx, p, row); {
		case err == nil:
		case errors.Is(err, authn.ErrForbidden), errors.Is(err, authn.ErrVisibilityDenied):
			continue
		default:
			return err
		}
		doc, ok, err := a.s.Triggers.Document(ctx, row)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		out.Instances = append(out.Instances, doc)
		last = &rows[i]
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func firstAfter(rows []triggers.Row, cur triggers.Row) int {
	i, _ := slices.BinarySearchFunc(rows, cur, triggers.CompareRows)
	for i < len(rows) && triggers.CompareRows(rows[i], cur) <= 0 {
		i++
	}
	return i
}

func (a *triggerAPI) get(w http.ResponseWriter, r *http.Request, p authn.Principal) error {
	if a.s.Triggers == nil {
		return journal.ErrNotFound
	}
	row, ok, err := a.s.Triggers.Lookup(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	if !ok {
		return journal.ErrNotFound
	}
	if err := a.readable(r.Context(), p, row); err != nil {
		return err
	}
	doc, ok, err := a.s.Triggers.Document(r.Context(), row)
	if err != nil {
		return err
	}
	if !ok {
		return journal.ErrNotFound
	}
	writeJSON(w, http.StatusOK, doc)
	return nil
}

var triggerListParams = []string{"trigger", "mode", "firing", "pageSize", "pageToken"}

func (a *triggerAPI) parse(v url.Values) (q triggers.Query, size int, after *triggerPageToken, fp string, err error) {
	for k, vs := range v {
		if !slices.Contains(triggerListParams, k) {
			return q, 0, nil, "", invalid("unknown parameter %q", k)
		}
		if len(vs) > 1 {
			return q, 0, nil, "", invalid("parameter %q given more than once", k)
		}
	}
	q.Trigger, q.Firing = v.Get("trigger"), v.Get("firing")
	q.Mode = v1alpha1.TriggerMode(v.Get("mode"))
	if q.Mode != "" && q.Mode != v1alpha1.TriggerModeShadow && q.Mode != v1alpha1.TriggerModeActive {
		return q, 0, nil, "", invalid("mode must be Shadow or Active")
	}
	if q.Firing != "" && q.Firing != "true" && q.Firing != "false" {
		return q, 0, nil, "", invalid("firing must be true or false")
	}
	size = defaultPageSize
	if s := v.Get("pageSize"); s != "" {
		if size, err = strconv.Atoi(s); err != nil || size < 1 {
			return q, 0, nil, "", invalid("pageSize must be a positive integer")
		}
	}
	size = min(size, a.s.Read.withDefaults().MaxPageSize)
	fp = q.Trigger + "\x00" + string(q.Mode) + "\x00" + q.Firing
	if tok := v.Get("pageToken"); tok != "" {
		if after, err = decodeTriggerToken(tok, fp); err != nil {
			return q, 0, nil, "", err
		}
	}
	return q, size, after, fp, nil
}

func encodeTriggerToken(r triggers.Row, fp string) string {
	b, _ := json.Marshal(triggerPageToken{Firing: r.Firing, LastFired: r.LastFired, ID: r.ID, Query: fp})
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeTriggerToken(s, fp string) (*triggerPageToken, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	var t triggerPageToken
	if err != nil || len(s) > maxTokenBytes || json.Unmarshal(b, &t) != nil || t.ID == "" {
		return nil, invalid("pageToken is not valid")
	}
	if t.Query != fp {
		return nil, invalid("pageToken was made for different filters")
	}
	return &t, nil
}
