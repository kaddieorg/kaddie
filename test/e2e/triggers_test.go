//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/authn"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/trigger"
)

const triggerNamespace = "e2e-trig"

// triggerStack is kaddie-sessions alone (no agent: a started session stays
// queued) plus the operator's view of it through kaddie-ui.
type triggerStack struct {
	api   string
	http  *http.Client
	since time.Time // sessions of earlier runs stay in the store
}

// sessionsImageArgs are the helm values that run kind-loaded kaddie-sessions
// and filesystem store images.
func sessionsImageArgs(t *testing.T) []string {
	t.Helper()
	sessionsRepo, sessionsDigest := splitImage(t, sessionsImageEnv)
	storeRepo, storeDigest := splitImage(t, storeFSImageEnv)
	return []string{
		"--set", "sessions.imagePullPolicy=Never",
		"--set", "sessions.image.repository=" + sessionsRepo,
		"--set", "sessions.image.digest=" + sessionsDigest,
		"--set", "sessions.store.filesystem.image.repository=" + storeRepo,
		"--set", "sessions.store.filesystem.image.digest=" + storeDigest,
	}
}

func newTriggerStack(t *testing.T, pool *x509.CertPool) *triggerStack {
	return &triggerStack{
		since: time.Now().Add(-time.Minute),
		api:   portForward(t, "svc/"+sessionsService, sessionsAPIPort),
		http:  &http.Client{Timeout: 45 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: sessionsDNS}}},
	}
}

func (s *triggerStack) fresh(sum session.Summary) bool {
	at, err := time.Parse(time.RFC3339Nano, sum.CreatedAt)
	return err == nil && !at.Before(s.since)
}

func (s *triggerStack) do(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, "https://"+s.api+path, r)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+audienceToken(t, "kaddie-ui", "kaddie-sessions"))
	req.Header.Set(authn.AssertionHeader, operatorAssertion(t))
	res, err := s.http.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, b
}

// instances returns the trigger instances of one trigger, retrying through
// 503 while no leader is elected.
func (s *triggerStack) instances(t *testing.T, name string) []trigger.Instance {
	t.Helper()
	// The store outlives a chart reinstall, so earlier runs' instances of a
	// trigger with this name are still listed; only the live trigger's count.
	live := &v1.SRETrigger{}
	if err := admin.Get(ctx, client.ObjectKey{Name: name}, live); err != nil {
		t.Fatal(err)
	}
	var out []trigger.Instance
	token := ""
	for {
		q := url.Values{"trigger": {name}, "pageSize": {"100"}}
		if token != "" {
			q.Set("pageToken", token)
		}
		var code int
		var body []byte
		for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(2 * time.Second) {
			code, body = s.do(t, "GET", "/v1/trigger-instances?"+q.Encode(), nil)
			if code != http.StatusServiceUnavailable || time.Now().After(deadline) {
				break
			}
		}
		if code != http.StatusOK {
			t.Fatalf("ListTriggerInstances: %d %s", code, body)
		}
		var page struct {
			Instances     []trigger.Instance `json:"instances"`
			NextPageToken string             `json:"nextPageToken"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatal(err)
		}
		for _, in := range page.Instances {
			if in.TriggerUID == live.UID {
				out = append(out, in)
			}
		}
		if page.NextPageToken == "" {
			return out
		}
		token = page.NextPageToken
	}
}

// activeInstances counts the trigger's Active instances.
func (s *triggerStack) activeInstances(t *testing.T, name string) int {
	t.Helper()
	n := 0
	for _, in := range s.instances(t, name) {
		if in.Mode == v1.TriggerModeActive {
			n++
		}
	}
	return n
}

// sessionsOf lists the sessions the named trigger started.
func (s *triggerStack) sessionsOf(t *testing.T, name string) []session.Summary {
	t.Helper()
	return s.sessionsWhere(t, func(sum session.Summary) bool { return sum.Trigger == name })
}

// sessionsOfAny lists every session whose source is a trigger.
func (s *triggerStack) sessionsOfAny(t *testing.T) []session.Summary {
	t.Helper()
	return s.sessionsWhere(t, func(sum session.Summary) bool { return sum.Source == session.SourceTrigger })
}

func (s *triggerStack) sessionsWhere(t *testing.T, keep func(session.Summary) bool) []session.Summary {
	t.Helper()
	var out []session.Summary
	token := ""
	for {
		q := url.Values{"pageSize": {"100"}}
		if token != "" {
			q.Set("pageToken", token)
		}
		code, body := s.do(t, "GET", "/v1/sessions?"+q.Encode(), nil)
		if code != http.StatusOK {
			t.Fatalf("ListSessions: %d %s", code, body)
		}
		var page struct {
			Sessions      []session.Summary `json:"sessions"`
			NextPageToken string            `json:"nextPageToken"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatal(err)
		}
		for _, sum := range page.Sessions {
			if keep(sum) && s.fresh(sum) {
				out = append(out, sum)
			}
		}
		if page.NextPageToken == "" {
			return out
		}
		token = page.NextPageToken
	}
}

func eventually(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	if err := wait.PollUntilContextTimeout(ctx, time.Second, timeout, true, func(context.Context) (bool, error) { return cond(), nil }); err != nil {
		t.Fatalf("timed out after %s waiting for %s", timeout, what)
	}
}

// stays checks cond holds for the whole of d.
func stays(t *testing.T, what string, d time.Duration, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(2 * time.Second) {
		if !cond() {
			t.Fatalf("%s did not hold", what)
		}
	}
}

func watchConfigMaps(name string, mode v1.TriggerMode) *v1.SRETrigger {
	return &v1.SRETrigger{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: v1.SRETriggerSpec{
			Mode: mode,
			Watch: &v1.WatchSource{
				APIVersion: "v1", Resource: "configmaps",
				When: "object.metadata.namespace == '" + triggerNamespace + "' && object.metadata.name.startsWith('broken-')",
				For:  "5s",
			},
			Session: v1.TriggerSession{Goal: "Look at the broken ConfigMap."},
		},
	}
}

func configMap(name string) *corev1.ConfigMap {
	return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: triggerNamespace}}
}

func validCondition(t *testing.T, name string) (status, reason string) {
	t.Helper()
	tr := &v1.SRETrigger{}
	if err := admin.Get(ctx, client.ObjectKey{Name: name}, tr); err != nil {
		t.Fatal(err)
	}
	for _, c := range tr.Status.Conditions {
		if c.Type == "Valid" {
			return string(c.Status), c.Reason
		}
	}
	return "", ""
}

func setConfig(t *testing.T, edit func(*v1.SREConfigSpec)) {
	t.Helper()
	cfg := &v1.SREConfig{}
	if err := admin.Get(ctx, client.ObjectKey{Name: "default"}, cfg); err != nil {
		t.Fatal(err)
	}
	edit(&cfg.Spec)
	if err := admin.Update(ctx, cfg); err != nil {
		t.Fatal(err)
	}
}

func TestTriggerEvaluator_HT17_HT18_HT20_HT25_HS11(t *testing.T) {
	top := t
	auditSince := apiserverNow(t)
	imageArgs := sessionsImageArgs(t)
	restoreChart(t)
	pool := installSessions(t, imageArgs...)
	ensureEnabledSREConfig(t)
	grantOperatorVisibility(t)
	t.Cleanup(func() {
		setConfig(t, func(s *v1.SREConfigSpec) { s.Mode, s.TriggersPaused = v1.ModeEnabled, false })
	})

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: triggerNamespace}}
	if err := admin.Create(ctx, ns); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Delete(ctx, ns) })
	t.Cleanup(func() { _ = admin.DeleteAllOf(ctx, &v1.SRETrigger{}) })

	s := newTriggerStack(t, pool)
	create := func(o client.Object) {
		t.Helper()
		if err := admin.Create(ctx, o); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("HT20 an invalid, unserved or unreadable trigger is Valid=False and becomes valid when the kind is readable", func(t *testing.T) {
		badExpr := watchConfigMaps("bad-expr", v1.TriggerModeShadow)
		badExpr.Spec.Watch.When = "object.metadata.name =="
		unserved := watchConfigMaps("unserved", v1.TriggerModeShadow)
		unserved.Spec.Watch.APIVersion, unserved.Spec.Watch.Resource = "example.com/v1", "widgets"
		secrets := watchConfigMaps("secrets", v1.TriggerModeShadow)
		secrets.Spec.Watch.Resource = "secrets"
		for _, tr := range []*v1.SRETrigger{badExpr, unserved, secrets} {
			create(tr)
		}
		for name, want := range map[string]string{"bad-expr": "InvalidExpression", "unserved": "Unreadable", "secrets": "Unreadable"} {
			eventually(t, name+" to become Valid=False/"+want, 2*time.Minute, func() bool {
				st, reason := validCondition(t, name)
				return st == "False" && reason == want
			})
		}

		role := &rbacv1.ClusterRole{
			ObjectMeta: metav1.ObjectMeta{Name: "kaddie-e2e-read-secrets"},
			Rules:      []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"get", "list", "watch"}}},
		}
		bind := &rbacv1.ClusterRoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: "kaddie-e2e-read-secrets"},
			RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: role.Name},
			Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: "kaddie-sessions", Namespace: systemNamespace}},
		}
		t.Cleanup(func() { deleteIfPresent(t, bind); deleteIfPresent(t, role) })
		create(role)
		create(bind)
		eventually(t, "the secrets trigger to become valid with no restart", 4*time.Minute, func() bool {
			st, _ := validCondition(t, "secrets")
			return st == "True"
		})
		if st, reason := validCondition(t, "bad-expr"); st != "False" || reason != "InvalidExpression" {
			t.Fatalf("a bad expression stays invalid: %s/%s", st, reason)
		}
		for _, name := range []string{"bad-expr", "unserved", "secrets"} {
			if err := admin.Delete(ctx, &v1.SRETrigger{ObjectMeta: metav1.ObjectMeta{Name: name}}); err != nil {
				t.Fatal(err)
			}
		}
	})

	create(watchConfigMaps("shadow-cm", v1.TriggerModeShadow))
	create(configMap("broken-1"))

	t.Run("HT17 a Shadow trigger records and starts nothing, and promotion starts sessions in new instances", func(t *testing.T) {
		eventually(t, "a firing Shadow instance", 2*time.Minute, func() bool {
			in := s.instances(t, "shadow-cm")
			return len(in) == 1 && in[0].CurrentlyFiring && in[0].Mode == v1.TriggerModeShadow && in[0].CountFired == 1
		})
		stays(t, "no session while Shadow", 20*time.Second, func() bool { return len(s.sessionsOf(t, "shadow-cm")) == 0 })
		shadowID := s.instances(t, "shadow-cm")[0].ID

		tr := &v1.SRETrigger{}
		if err := admin.Get(ctx, client.ObjectKey{Name: "shadow-cm"}, tr); err != nil {
			t.Fatal(err)
		}
		tr.Spec.Mode = v1.TriggerModeActive
		if err := admin.Update(ctx, tr); err != nil {
			t.Fatal(err)
		}
		eventually(t, "an Active instance and its session", 2*time.Minute, func() bool {
			var active *trigger.Instance
			for _, in := range s.instances(t, "shadow-cm") {
				if in.Mode == v1.TriggerModeActive && in.CurrentlyFiring {
					active = &in
				}
			}
			ss := s.sessionsOf(t, "shadow-cm")
			return active != nil && len(ss) == 1 && ss[0].TriggerInstance == active.ID && ss[0].Source == session.SourceTrigger
		})
		eventually(t, "the Shadow instance to stop firing, as nothing matches in Shadow mode any more", time.Minute, func() bool {
			for _, in := range s.instances(t, "shadow-cm") {
				if in.ID == shadowID && in.CurrentlyFiring {
					return false
				}
			}
			return true
		})
		if n := len(s.instances(t, "shadow-cm")); n != 2 {
			t.Fatalf("%d instances after promotion, want the old Shadow one and a new Active one", n)
		}
	})

	t.Run("HT25 triggersPaused and Halted fire nothing and write nothing, and resume when lifted", func(t *testing.T) {
		before := len(s.instances(t, "shadow-cm"))
		for _, tc := range []struct {
			name  string
			set   func(*v1.SREConfigSpec)
			lift  func(*v1.SREConfigSpec)
			child string
		}{
			{"triggersPaused", func(c *v1.SREConfigSpec) { c.TriggersPaused = true }, func(c *v1.SREConfigSpec) { c.TriggersPaused = false }, "broken-paused"},
			{"Halted", func(c *v1.SREConfigSpec) { c.Mode = v1.ModeHalted }, func(c *v1.SREConfigSpec) { c.Mode = v1.ModeEnabled }, "broken-halted"},
		} {
			setConfig(t, tc.set)
			time.Sleep(5 * time.Second)
			create(configMap(tc.child))
			sess := len(s.sessionsOfAny(t))
			stays(t, tc.name+": no instance, no session", 25*time.Second, func() bool {
				return len(s.instances(t, "shadow-cm")) == before && len(s.sessionsOfAny(t)) == sess
			})
			setConfig(t, tc.lift)
			before++
			eventually(t, tc.name+" lifted: the object that matched meanwhile fires", 2*time.Minute, func() bool {
				return len(s.instances(t, "shadow-cm")) == before
			})
		}
	})

	t.Run("HS11 a restart keeps every instance and fires nothing", func(t *testing.T) {
		want := map[string]int{}
		for _, in := range s.instances(t, "shadow-cm") {
			want[in.ID] = in.CountFired
		}
		sessionsBefore := len(s.sessionsOf(t, "shadow-cm"))
		if _, err := kubectlE("-n", systemNamespace, "delete", "pod", "-l", "app.kubernetes.io/name="+sessionsService, "--wait=true"); err != nil {
			t.Fatal(err)
		}
		waitRolledOut(t, sessionsService)
		s.api = portForward(top, "svc/"+sessionsService, sessionsAPIPort)
		eventually(t, "the instances after the restart", 3*time.Minute, func() bool { return len(s.instances(t, "shadow-cm")) == len(want) })
		stays(t, "no fire after the restart", 30*time.Second, func() bool { return len(s.sessionsOf(t, "shadow-cm")) == sessionsBefore })
		for _, in := range s.instances(t, "shadow-cm") {
			if c, ok := want[in.ID]; !ok || c != in.CountFired {
				t.Errorf("instance %s countFired %d after the restart, was %d (known %v)", in.ID, in.CountFired, c, ok)
			}
		}
		// status.instances counts the instances of the trigger's current mode.
		activeCount := s.activeInstances(t, "shadow-cm")
		statusLog := time.Time{}
		eventually(t, "the status to show the instances and the fires of before the restart", 3*time.Minute, func() bool {
			tr := &v1.SRETrigger{}
			if err := admin.Get(ctx, client.ObjectKey{Name: "shadow-cm"}, tr); err != nil {
				t.Fatal(err)
			}
			st := tr.Status
			if time.Since(statusLog) > 20*time.Second {
				statusLog = time.Now()
				t.Logf("status after the restart: instances %v, firedToday %v, want %d active instances", deref(st.Instances), deref(st.FiredToday), activeCount)
			}
			return st.Instances != nil && int(*st.Instances) == activeCount && st.FiredToday != nil && *st.FiredToday > 0
		})
	})

	t.Run("HT18 an outcome resumes the proposal's session and a deleted session is skipped", func(t *testing.T) {
		// kaddie-sessions installs proposal-outcome: this runs the trigger an
		// operator gets, not one the test wrote.
		eventually(t, "kaddie-sessions' proposal-outcome to be Valid", 2*time.Minute, func() bool {
			st, _ := validCondition(t, "proposal-outcome")
			return st == "True"
		})
		start := func() (int, []byte) {
			return s.do(t, "POST", "/v1/sessions", map[string]string{"message": "e2e proposal session", "clientRequestId": fmt.Sprintf("e2e-%d", time.Now().UnixNano())})
		}
		code, body := start()
		for deadline := time.Now().Add(90 * time.Second); code == http.StatusServiceUnavailable && time.Now().Before(deadline); time.Sleep(2 * time.Second) {
			code, body = start()
		}
		var started struct{ SessionID string }
		if code != http.StatusCreated || json.Unmarshal(body, &started) != nil || started.SessionID == "" {
			t.Fatalf("StartSession: %d %s", code, body)
		}
		inputs := func(id string) uint64 {
			code, body := s.do(t, "GET", "/v1/sessions/"+id+"?fromSeq=0&limit=1", nil)
			var page struct{ Summary session.Summary }
			if code != http.StatusOK || json.Unmarshal(body, &page) != nil {
				t.Fatalf("GetSession: %d %s", code, body)
			}
			return page.Summary.LastInputSeq
		}
		before := inputs(started.SessionID)

		planted := map[string]bool{}
		for _, sid := range []string{started.SessionID, "ses_deleted_by_retention"} {
			p := newAPIProposal()
			p.Spec.SessionID = sid
			create(p)
			planted[p.Name] = true
			p.Status.Execution = &v1.ExecutionStatus{Phase: "Executed", ActedBy: operatorEmail, ActedAt: &metav1.Time{Time: time.Now()}}
			if err := operator(t).Status().Update(ctx, p); err != nil {
				t.Fatal(err)
			}
		}
		eventually(t, "the session to be resumed with the outcome", 2*time.Minute, func() bool { return inputs(started.SessionID) > before })
		eventually(t, "SessionGone to be counted for the deleted session", 2*time.Minute, func() bool {
			tr := &v1.SRETrigger{}
			if err := admin.Get(ctx, client.ObjectKey{Name: "proposal-outcome"}, tr); err != nil {
				t.Fatal(err)
			}
			return tr.Status.SuppressedToday["SessionGone"] >= 1
		})
		n := 0
		for _, in := range s.instances(t, "proposal-outcome") {
			if in.Subject.Object != nil && planted[in.Subject.Object.Name] {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("%d proposal-outcome instances for the two planted proposals, want only the live session's", n)
		}
		deleteAllProposals(t)
	})

	t.Run("HT20 kaddie-sessions' only API writes are trigger status, proposal deletes, its lease and proposal-outcome", func(t *testing.T) {
		time.Sleep(6 * time.Second) // the API server writes the audit log asynchronously
		// The token and access reviews of harness §3.6 and the readability
		// check of store §15 (a SelfSubjectAccessReview) persist nothing.
		reviews := map[string]string{
			"tokenreviews":             "authentication.k8s.io",
			"subjectaccessreviews":     "authorization.k8s.io",
			"selfsubjectaccessreviews": "authorization.k8s.io",
		}
		seen := map[string]int{}
		statusWrites := 0
		for _, e := range auditEvents(t, func(e auditEvent) bool {
			return !e.RequestReceived.Before(auditSince) && e.User.Username == saName(sessionsService) && isWrite(e.Verb)
		}, 0) {
			var group, res, sub, ns, name string
			if r := e.ObjectRef; r != nil {
				group, res, sub, ns, name = r.APIGroup, r.Resource, r.Subresource, r.Namespace, r.Name
			}
			seen[fmt.Sprintf("(%s, %s, %s, %s)", e.Verb, res, sub, name)]++
			switch {
			case group == v1.Group && res == "sretriggers" && sub == "status" && (e.Verb == "update" || e.Verb == "patch"):
				statusWrites++
			case group == v1.Group && res == "sreproposals" && sub == "" && e.Verb == "delete":
			case group == "coordination.k8s.io" && res == "leases" && sub == "" && ns == systemNamespace && name == "kaddie-sessions-leader" &&
				slices.Contains([]string{"create", "update", "patch"}, e.Verb):
			case group == v1.Group && res == "sretriggers" && sub == "" && name == "proposal-outcome" && (e.Verb == "create" || e.Verb == "delete"):
			case e.Verb == "create" && sub == "" && reviews[res] != "" && reviews[res] == group:
			default:
				code := 0
				if e.ResponseStatus != nil {
					code = e.ResponseStatus.Code
				}
				t.Errorf("kaddie-sessions made a write harness §7 doesn't allow: %s %s/%s/%s %s/%s -> %d (%s)", e.Verb, group, res, sub, ns, name, code, e.RequestURI)
			}
		}
		for _, k := range slices.Sorted(maps.Keys(seen)) {
			t.Logf("kaddie-sessions wrote %s x%d", k, seen[k])
		}
		if statusWrites == 0 {
			t.Error("the audit log shows no sretriggers/status write by kaddie-sessions, so the check saw none of its writes")
		}
	})
}

func deref(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}
