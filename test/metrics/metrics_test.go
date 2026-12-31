package metrics

import (
	"context"
	"log/slog"
	"net"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	v1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/kaddieorg/kaddie/pkg/agent"
	"github.com/kaddieorg/kaddie/pkg/gitadapter"
	"github.com/kaddieorg/kaddie/pkg/killswitch"
	"github.com/kaddieorg/kaddie/pkg/redact"
	sessionserver "github.com/kaddieorg/kaddie/pkg/sessions/server"
	toolsapp "github.com/kaddieorg/kaddie/pkg/tools/app"
	uiserver "github.com/kaddieorg/kaddie/pkg/ui/server"
)

// family is what a registry's Desc reports for one metric family.
type family struct {
	labels []string
	help   string
}

var descRE = regexp.MustCompile(`fqName: "([^"]+)", help: "((?:[^"\\]|\\.)*)", unit: "[^"]*", constLabels: \{[^}]*\}, variableLabels: \{([^}]*)\}`)

// describe collects the Descs a registry reports. An empty CounterVec has no
// series to Gather, so Describe is the only complete list.
func describe(t *testing.T, reg *prometheus.Registry) map[string]family {
	t.Helper()
	ch := make(chan *prometheus.Desc)
	go func() {
		reg.Describe(ch)
		close(ch)
	}()
	out := map[string]family{}
	for d := range ch {
		sm := descRE.FindStringSubmatch(d.String())
		if sm == nil {
			t.Fatalf("cannot read the Desc %s", d)
		}
		var labels []string
		if body := strings.TrimSpace(sm[3]); body != "" {
			for _, l := range strings.Split(body, ",") {
				labels = append(labels, strings.TrimSpace(l))
			}
		}
		out[sm[1]] = family{labels: labels, help: sm[2]}
	}
	return out
}

type noCRDs struct{}

func (noCRDs) CRD(context.Context, schema.GroupKind) (*v1.CustomResourceDefinition, error) {
	return nil, nil
}

// registries builds each component's registry through the function its main
// uses.
func registries(t *testing.T) map[Component]*prometheus.Registry {
	t.Helper()
	agentReg, _ := agent.NewRegistry()

	red, err := redact.New(redact.Config{Key: []byte(strings.Repeat("k", redact.MinKeyBytes)), CRDs: noCRDs{}})
	if err != nil {
		t.Fatal(err)
	}
	toolsReg, _, err := toolsapp.NewRegistry(red, killswitch.NewModeGauge())
	if err != nil {
		t.Fatal(err)
	}

	// A dynamic client and a webhook listener make NewApp build the trigger
	// evaluator and the webhook handler, which register their own metrics.
	sessionsReg := prometheus.NewRegistry()
	hooks, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hooks.Close() })
	if _, err := sessionserver.NewApp(sessionserver.AppConfig{}, sessionserver.Deps{
		Registry: sessionsReg, Kube: kubefake.NewSimpleClientset(),
		Dynamic: dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), Webhooks: hooks,
	}); err != nil {
		t.Fatal(err)
	}

	adapter, err := gitadapter.New(gitadapter.Config{
		Rest: &rest.Config{Host: "https://127.0.0.1:1"}, RenderDir: t.TempDir(), PushDir: t.TempDir(), Log: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}

	return map[Component]*prometheus.Registry{
		Agent:      agentReg,
		Sessions:   sessionsReg,
		Tools:      toolsReg,
		UI:         uiserver.NewMetrics("test").Registry,
		GitAdapter: adapter.Registry,
	}
}

func TestMetrics_EveryV1MetricExistsWithExactlyItsLabels(t *testing.T) {
	for comp, reg := range registries(t) {
		got := describe(t, reg)
		for _, want := range V1[comp] {
			f, ok := got[want.Name]
			if !ok {
				t.Errorf("%s registers no %s", comp, want.Name)
				continue
			}
			if !slices.Equal(f.labels, want.Labels) {
				t.Errorf("%s: %s has labels %v, want %v", comp, want.Name, f.labels, want.Labels)
			}
		}
	}
}

func TestMetrics_NoMetricCarriesAForbiddenLabel(t *testing.T) {
	for comp, reg := range registries(t) {
		for name, f := range describe(t, reg) {
			for _, l := range f.labels {
				if slices.Contains(Forbidden, strings.ToLower(l)) {
					t.Errorf("%s: %s carries the forbidden label %q", comp, name, l)
				}
			}
		}
	}
}

// Every kaddie_ metric a registry carries is in the table, so a new metric
// can't ship without its labels being reviewed, and a metric the table lists
// as later can't ship without moving to V1.
func TestMetrics_EveryKaddieMetricIsInTheTable(t *testing.T) {
	for comp, reg := range registries(t) {
		known := map[string]bool{}
		for _, x := range V1[comp] {
			known[x.Name] = true
		}
		for name := range describe(t, reg) {
			if !strings.HasPrefix(name, "kaddie_") || known[name] {
				continue
			}
			if owner, later := Later[name]; later {
				t.Errorf("%s carries %s, which the table lists as later (%s): move it to V1", comp, name, owner)
				continue
			}
			t.Errorf("%s carries %s, which the table doesn't list", comp, name)
		}
	}
}
