package detections

import (
	"os"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/kaddieorg/kaddie/test/internal/testutil"
)

type policy struct {
	APIVersion string   `json:"apiVersion"`
	Kind       string   `json:"kind"`
	OmitStages []string `json:"omitStages"`
	Rules      []struct {
		Level     string   `json:"level"`
		Users     []string `json:"users"`
		Verbs     []string `json:"verbs"`
		Resources []struct {
			Group     string   `json:"group"`
			Resources []string `json:"resources"`
		} `json:"resources"`
	} `json:"rules"`
}

func loadPolicy(t *testing.T, raw []byte) policy {
	t.Helper()
	var p policy
	if err := yaml.UnmarshalStrict(raw, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// level is the audit level the policy gives a request, by the kube-apiserver's
// rules: the first rule that matches wins, and no match records nothing.
func (p policy) level(user, verb, group, resource, subresource string) string {
	name := resource
	if subresource != "" {
		name += "/" + subresource
	}
	has := func(list []string, v string) bool { return len(list) == 0 || contains(list, v) }
	for _, r := range p.Rules {
		if !has(r.Users, user) || !has(r.Verbs, verb) {
			continue
		}
		matched := len(r.Resources) == 0
		for _, rr := range r.Resources {
			if rr.Group == group && has(rr.Resources, name) {
				matched = true
			}
		}
		if matched {
			return r.Level
		}
	}
	return "None"
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func str(m map[string]any, path ...string) string {
	var cur any = m
	for _, k := range path {
		mm, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = mm[k]
	}
	s, _ := cur.(string)
	return s
}

// The kind cluster's policy is the deploy policy followed by the extra rules
// the tests need, so what the detections see in kind is what a deployer's
// cluster records under deploy/audit/policy.yaml.
func TestAuditPolicy_KindRunsTheDeployRulesFirstAndUnchanged(t *testing.T) {
	deploy := testutil.MustRead("deploy", "audit", "policy.yaml")
	tail := testutil.MustRead("test", "infra", "audit-policy-tail.yaml")
	kind := loadPolicy(t, append(append([]byte{}, deploy...), tail...))
	dep := loadPolicy(t, deploy)
	if len(kind.Rules) != len(dep.Rules)+2 {
		t.Fatalf("kind has %d rules, the deploy policy %d: the tail adds two", len(kind.Rules), len(dep.Rules))
	}
	for i := range dep.Rules {
		a, _ := yaml.Marshal(dep.Rules[i])
		b, _ := yaml.Marshal(kind.Rules[i])
		if string(a) != string(b) {
			t.Errorf("rule %d differs between the deploy and kind policies", i+1)
		}
	}
	if sh, err := os.ReadFile(testutil.Path("test", "infra", "kind-up.sh")); err != nil || !strings.Contains(string(sh), "deploy/audit/policy.yaml") || !strings.Contains(string(sh), "audit-policy-tail.yaml") {
		t.Errorf("kind-up.sh does not build its policy from the deploy policy and the tail (%v)", err)
	}
}

// Under the deploy policy alone, the rules that read an RBAC, CRD or kaddie.org
// event get it at the level they need. The rules over writes to other
// resources depend on the deployer's baseline policy recording writes, as base
// §9.3 says, and the test names which.
func TestAuditPolicy_TheDeployPolicyRecordsWhatTheRulesRead(t *testing.T) {
	p := loadPolicy(t, testutil.MustRead("deploy", "audit", "policy.yaml"))
	rules := sigmaRules(t)
	events, expect := readFixtures(t, testutil.Path("test", "detections", "testdata", "audit"))

	needsBaseline := map[string]bool{
		"d2-proposal-suffix-from-plain-client": true,
		"d4-write-to-kube-system":              true,
		"ud4-ui-write-outside-the-allowlist":   true,
		"ud5-token-by-admin":                   true,
	}
	for name, e := range events {
		if len(expect[name]) == 0 {
			continue
		}
		level := p.level(str(e, "user", "username"), str(e, "verb"), str(e, "objectRef", "apiGroup"),
			str(e, "objectRef", "resource"), str(e, "objectRef", "subresource"))
		switch {
		case needsBaseline[name]:
			if level != "None" {
				t.Errorf("%s: the deploy policy records it at %s, so it need not be listed as needing the baseline", name, level)
			}
		case level == "None":
			t.Errorf("%s fires %v but the deploy policy would not record it", name, expect[name])
		}
		if (name == "d11-mode-change" || name == "ud5-binding-for-the-ui-serviceaccount") && level != "RequestResponse" {
			t.Errorf("%s reads the request body but the deploy policy records it at %s", name, level)
		}
	}

	// A rule that reads the request body must be one the deploy policy gives it.
	for file, r := range rules {
		raw, _ := os.ReadFile(testutil.Path("deploy", "detections", "sigma", file))
		if strings.Contains(string(raw), "requestObject.") && r.LogSource.Product == "kubernetes" {
			switch specID(t, r) {
			case "D11", "UD5", "GD1", "GD8":
			default:
				t.Errorf("%s reads requestObject but is not one the audit-policy docs say needs it", file)
			}
		}
	}
}
