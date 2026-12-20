//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agenttools "github.com/kaddieorg/kaddie/pkg/agent/tools"
	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

var proposeIDs = api.IDs{Session: "ses-e2e-propose", Run: "run-e2e-propose"}

// TestT29_T30_T34_T44_ProposeThroughKaddieTools runs the chart's kaddie-tools
// on the kind cluster and drives propose with the agent's client and token,
// then looks at what exists with kubectl's own view (the admin client): a
// draft with a placeholder is created only with a riskExplanation (T34), and
// nothing is created while SREConfig is Halted (T29) or missing (T30), or for
// an Api proposal while api.enabled is false, except the kaddie-agent-read
// patch (T44). The agent's half of each, with the mock LLM, is T5.2's e2e.
func TestT29_T30_T34_T44_ProposeThroughKaddieTools(t *testing.T) {
	repo, digest := splitImage(t, toolsImageEnv)
	restoreChart(t)
	caPEM := installTools(t, repo, digest)
	ensureEnabledSREConfig(t)
	t.Cleanup(func() { ensureEnabledSREConfig(t); setAPIEnabled(t, true) })

	forward := portForward(t, "svc/"+toolsService, toolsAPIPort)
	dir := t.TempDir()
	caFile, tokenFile := filepath.Join(dir, "ca.crt"), filepath.Join(dir, "token")
	writeE2EFile(t, caFile, caPEM)
	writeE2EFile(t, tokenFile, audienceToken(t, "kaddie-agent", "kaddie-tools"))
	agent, err := agenttools.New(agenttools.Config{Endpoint: "https://" + forward, TokenFile: tokenFile, CAFile: caFile, Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	_, err = agent.Catalog(ctx, proposeIDs)
	if err != nil {
		t.Fatal(err)
	}
	propose := func(args string) (api.ProposalCreated, *api.Error) {
		t.Helper()
		res, err := agent.Call(ctx, proposeIDs, "propose", json.RawMessage(args))
		var e *api.Error
		if errors.As(err, &e) {
			return api.ProposalCreated{}, e
		}
		if err != nil {
			t.Fatalf("propose: %v", err)
		}
		var pc api.ProposalCreated
		if err := json.Unmarshal([]byte(res.Content), &pc); err != nil || res.ContentType != api.ContentTypeProposalCreated {
			t.Fatalf("result %q: %v\n%s", res.ContentType, err, res.Content)
		}
		return pc, nil
	}
	mine := func() []v1.SREProposal {
		t.Helper()
		var list v1.SREProposalList
		if err := admin.List(ctx, &list, client.InNamespace(systemNamespace)); err != nil {
			t.Fatal(err)
		}
		var out []v1.SREProposal
		for _, p := range list.Items {
			if p.Spec.RunID == proposeIDs.Run {
				out = append(out, p)
			}
		}
		return out
	}
	waitMode := func(want string) {
		t.Helper()
		err := wait.PollUntilContextTimeout(ctx, time.Second, time.Minute, true, func(context.Context) (bool, error) {
			m, err := agent.Mode(ctx, proposeIDs)
			return err == nil && m.Mode == want, nil
		})
		if err != nil {
			t.Fatalf("mode never became %s", want)
		}
	}
	draft := func(namespace, justification, extra string) string {
		return fmt.Sprintf(`{"requests":[{"verb":"patch","apiVersion":"apps/v1","resource":"deployments","subresource":"scale","namespace":%q,"name":"api","patchType":"application/merge-patch+json","body":"{\"spec\":{\"replicas\":3}}"}],"justification":%q%s}`,
			namespace, justification, extra)
	}

	t.Run("T34 a placeholder is created only with a riskExplanation", func(t *testing.T) {
		args := func(explanation string) string {
			return `{"requests":[{"verb":"patch","apiVersion":"v1","resource":"configmaps","namespace":"default","name":"app","patchType":"application/merge-patch+json",` +
				`"body":"{\"data\":{\"dsn\":\"postgres://app:<redacted:uri-password:ab12cd34>@db:5432/orders\"}}"}],"justification":"restore the old dsn"` + explanation + `}`
		}
		if _, e := propose(args("")); e == nil || e.Reason != api.ReasonRiskExplanationRequired {
			t.Fatalf("without an explanation: %v, want RiskExplanationRequired", e)
		}
		if n := len(mine()); n != 0 {
			t.Fatalf("%d proposals after the refusal", n)
		}
		pc, e := propose(args(`,"riskExplanation":"RedactedPlaceholder: the old DSN exists only in that Secret."`))
		if e != nil {
			t.Fatal(e)
		}
		got := mine()
		if len(got) != 1 || got[0].Name != pc.Name || got[0].Spec.SessionID != proposeIDs.Session {
			t.Errorf("proposals = %+v", got)
		}
	})

	t.Run("T29 Halted creates no proposal", func(t *testing.T) {
		before := len(mine())
		setE2EMode(t, v1.ModeHalted)
		waitMode("Halted")
		if _, e := propose(draft("halted-ns", "scale", "")); e == nil || e.Reason != api.ReasonHalted {
			t.Errorf("Halted: %v, want Halted", e)
		}
		if n := len(mine()); n != before {
			t.Errorf("%d proposals, was %d", n, before)
		}
		setE2EMode(t, v1.ModeEnabled)
		waitMode("Enabled")
	})

	t.Run("T30 a missing SREConfig creates no proposal", func(t *testing.T) {
		before := len(mine())
		if err := admin.Delete(ctx, &v1.SREConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}}); err != nil && !apierrors.IsNotFound(err) {
			t.Fatal(err)
		}
		waitMode("Halted")
		if _, e := propose(draft("missing-ns", "scale", "")); e == nil || e.Reason != api.ReasonHalted {
			t.Errorf("no SREConfig: %v, want Halted", e)
		}
		if n := len(mine()); n != before {
			t.Errorf("%d proposals, was %d", n, before)
		}
		ensureEnabledSREConfig(t)
		waitMode("Enabled")
	})

	t.Run("T44 api.enabled false creates no Api proposal except the read-role patch", func(t *testing.T) {
		before := len(mine())
		setAPIEnabled(t, false)
		if _, e := propose(draft("apioff-ns", "scale", "")); e == nil || e.Reason != api.ReasonAPIProposalsDisabled {
			t.Errorf("an ordinary proposal: %v, want ApiProposalsDisabled", e)
		}
		if n := len(mine()); n != before {
			t.Errorf("%d proposals, was %d", n, before)
		}
		read := `{"requests":[{"verb":"patch","apiVersion":"rbac.authorization.k8s.io/v1","resource":"clusterroles","name":"kaddie-agent-read","patchType":"application/json-patch+json",` +
			`"body":"[{\"op\":\"add\",\"path\":\"/rules/-\",\"value\":{\"apiGroups\":[\"cert-manager.io\"],\"resources\":[\"certificates\"],\"verbs\":[\"get\",\"list\",\"watch\"]}}]"}],"justification":"read certificates"}`
		if _, e := propose(read); e != nil {
			t.Errorf("the read-role patch: %v", e)
		}
		if n := len(mine()); n != before+1 {
			t.Errorf("%d proposals, want %d", n, before+1)
		}
	})

}

func setAPIEnabled(t *testing.T, enabled bool) {
	t.Helper()
	cfg := &v1.SREConfig{}
	if err := admin.Get(ctx, client.ObjectKey{Name: "default"}, cfg); err != nil {
		if apierrors.IsNotFound(err) {
			return
		}
		t.Fatal(err)
	}
	cfg.Spec.API.Enabled = &enabled
	if err := admin.Update(ctx, cfg); err != nil {
		t.Fatal(err)
	}
}
