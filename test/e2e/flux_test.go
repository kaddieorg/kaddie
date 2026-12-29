//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"helm.sh/helm/v4/pkg/strvals"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/kaddieorg/kaddie/pkg/ownership"
	"github.com/kaddieorg/kaddie/pkg/proposal"
)

const (
	installRepository = "kaddie-install"
	installValuesFile = "kaddie-values.yaml" // beside the chart in the repository
)

// fluxInstall is the chart, deployed by Flux's helm-controller from a git
// repository that holds the chart and the values. The HelmRelease has the name
// and namespace of the release the other tests install by hand.
type fluxInstall struct {
	git      *gitea
	manifest string
}

func newFluxInstall(t *testing.T, extra ...proposal.ReadType) *fluxInstall {
	t.Helper()
	g := startGitea(t)
	if _, err := kubectlE("-n", "flux-system", "rollout", "status", "deploy/source-controller", "deploy/helm-controller", "--timeout=1m"); err != nil {
		t.Fatalf("%v\nInstall Flux's controllers with test/infra/flux-up.sh", err)
	}
	files := []gitFile{newFile(installValuesFile, installValues(t, extra))}
	err := fs.WalkDir(os.DirFS(chartPath()), ".", func(name string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, newFile("charts/kaddie/"+name, string(mustReadFile(t, filepath.Join(chartPath(), name)))))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	g.repository(t, installRepository, files...)

	credentials := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: installRepository, Namespace: releaseNamespace},
		StringData: map[string]string{"username": giteaUser, "password": g.token}}
	t.Cleanup(func() { deleteIfPresent(t, credentials) })
	upsertSecret(t, credentials)

	f := &fluxInstall{git: g, manifest: filepath.Join(t.TempDir(), "flux.yaml")}
	writeE2EFile(t, f.manifest, fmt.Sprintf(`apiVersion: source.toolkit.fluxcd.io/v1
kind: GitRepository
metadata: {name: %[1]s, namespace: %[3]s}
spec:
  interval: 1h
  url: %[4]s
  ref: {branch: main}
  secretRef: {name: %[1]s}
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: %[2]s, namespace: %[3]s}
spec:
  interval: 1h
  timeout: 2m
  driftDetection: {mode: enabled}
  chart:
    spec:
      chart: charts/kaddie
      reconcileStrategy: Revision
      sourceRef: {kind: GitRepository, name: %[1]s}
      valuesFiles: [charts/kaddie/values.yaml, %[5]s]
`, installRepository, releaseName, releaseNamespace, g.entry(installRepository).URL, installValuesFile))
	t.Cleanup(f.uninstall(t))
	return f
}

// installValues is defaultValues as a values file, with extra read types.
func installValues(t *testing.T, extra []proposal.ReadType) string {
	t.Helper()
	values := map[string]any{}
	for _, arg := range defaultValues {
		if arg == "--set" {
			continue
		}
		if err := strvals.ParseInto(arg, values); err != nil {
			t.Fatal(err)
		}
	}
	values["agentRead"] = map[string]any{"extraResources": extra}
	b, err := yaml.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (f *fluxInstall) uninstall(t *testing.T) func() {
	return func() {
		t.Helper()
		if _, err := kubectlE("delete", "-f", f.manifest, "--ignore-not-found", "--timeout=3m"); err != nil {
			t.Error(err)
		}
		if err := waitNamespaceGone(); err != nil {
			t.Error(err)
		}
	}
}

// deploy creates the HelmRelease and waits until it has deployed the
// repository's main branch.
func (f *fluxInstall) deploy(t *testing.T) {
	t.Helper()
	kubectl(t, "apply", "-f", f.manifest)
	f.waitDeployed(t)
}

// setExtraResources commits agentRead.extraResources to git and waits until
// helm-controller has deployed the commit.
func (f *fluxInstall) setExtraResources(t *testing.T, extra ...proposal.ReadType) {
	t.Helper()
	change := newFile(installValuesFile, installValues(t, extra))
	change.Operation, change.SHA = "update", f.git.blob(t, installRepository, installValuesFile)
	f.git.commit(t, installRepository, "main", change)
	f.request(t, "gitrepository/"+installRepository, "requestedAt")
	f.waitDeployed(t)
}

// request sets annotations that ask Flux to reconcile an object now.
func (f *fluxInstall) request(t *testing.T, object string, annotations ...string) {
	t.Helper()
	args := []string{"-n", releaseNamespace, "annotate", "--overwrite", object}
	now := time.Now().Format(time.RFC3339Nano)
	for _, a := range annotations {
		args = append(args, "reconcile.fluxcd.io/"+a+"="+now)
	}
	kubectl(t, args...)
}

// waitDeployed waits until the HelmRelease is Ready with main's newest commit.
func (f *fluxInstall) waitDeployed(t *testing.T) {
	t.Helper()
	var tip struct {
		Commit struct{ ID string }
	}
	f.git.do(t, http.MethodGet, "/repos/"+giteaUser+"/"+installRepository+"/branches/main", nil, &tip)
	var last string
	err := wait.PollUntilContextTimeout(ctx, 2*time.Second, 4*time.Minute, true, func(context.Context) (bool, error) {
		out, err := kubectlE("-n", releaseNamespace, "get", "helmrelease", releaseName, "-o", "json")
		if err != nil {
			return false, err
		}
		var hr struct {
			Metadata struct {
				Generation  int64
				Annotations map[string]string
			}
			Status struct {
				ObservedGeneration     int64
				LastAttemptedRevision  string
				LastHandledReconcileAt string
				Conditions             []metav1.Condition
				History                []struct{ ChartVersion, Status string }
			}
		}
		if err := json.Unmarshal([]byte(out), &hr); err != nil {
			return false, err
		}
		status, _ := json.Marshal(hr.Status)
		last = string(status)
		ready := slices.ContainsFunc(hr.Status.Conditions, func(c metav1.Condition) bool { return c.Type == "Ready" && c.Status == metav1.ConditionTrue })
		_, build, _ := strings.Cut(hr.Status.LastAttemptedRevision, "+")
		revision, _, _ := strings.Cut(build, ".")
		return ready && revision != "" && strings.HasPrefix(tip.Commit.ID, revision) &&
			hr.Status.ObservedGeneration == hr.Metadata.Generation &&
			hr.Status.LastHandledReconcileAt == hr.Metadata.Annotations["reconcile.fluxcd.io/requestedAt"], nil
	})
	if err != nil {
		logs, _ := kubectlE("-n", "flux-system", "logs", "deploy/helm-controller", "--tail=20")
		t.Fatalf("the HelmRelease isn't deployed at %s: %v\n%s\n%s", tip.Commit.ID, err, last, logs)
	}
	t.Logf("helm-controller: %s", last)
}

// agentReadRole is the live kaddie-agent-read and who deploys it.
func agentReadRole(t *testing.T) (rules []rbacv1.PolicyRule, owner ownership.Owner) {
	t.Helper()
	role := &rbacv1.ClusterRole{}
	if err := admin.Get(ctx, client.ObjectKey{Name: proposal.AgentReadRole}, role); err != nil {
		t.Fatal(err)
	}
	owner, _ = ownership.Of(role, rbacv1.SchemeGroupVersion.WithKind("ClusterRole"))
	return role.Rules, owner
}

// addRule adds read access to a type in the cluster, as an operator does by hand.
func addRule(t *testing.T, typ proposal.ReadType) {
	t.Helper()
	kubectl(t, "patch", "clusterrole", proposal.AgentReadRole, "--type=json", "-p", fmt.Sprintf(
		`[{"op":"add","path":"/rules/-","value":{"apiGroups":[%q],"resources":[%q],"verbs":["get","list","watch"]}}]`, typ.Group, typ.Resource))
}

func readRule(typ proposal.ReadType) rbacv1.PolicyRule {
	return rbacv1.PolicyRule{APIGroups: []string{typ.Group}, Resources: []string{typ.Resource}, Verbs: []string{"get", "list", "watch"}}
}

func TestT27_FluxDeploysTheReadRole(t *testing.T) {
	var (
		certificates = proposal.ReadType{Group: "cert-manager.io", Resource: "certificates"}
		applications = proposal.ReadType{Group: "argoproj.io", Resource: "applications"}
		widgets      = proposal.ReadType{Group: "example.com", Resource: "widgets"}
		flux         = ownership.Owner{Reconciler: ownership.FluxHelmRelease, Application: releaseNamespace + "/" + releaseName}
	)
	restoreChart(t)
	t.Cleanup(func() {
		deleteIfPresent(t, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: proposal.AgentReadRole}})
	})
	resetAgentRead(t)
	shipped, owner := agentReadRole(t)
	if owner != (ownership.Owner{}) {
		t.Fatalf("a chart installed by hand has the owner %s on its read role", owner)
	}
	expect := func(t *testing.T, owner ownership.Owner, extra ...proposal.ReadType) {
		t.Helper()
		want := slices.Clone(shipped)
		for _, typ := range extra {
			want = append(want, readRule(typ))
		}
		rules, got := agentReadRole(t)
		if !reflect.DeepEqual(rules, want) {
			t.Errorf("the live role has %d rules ending in %+v, want the shipped allowlist and %v", len(rules), rules[len(rules)-1], extra)
		}
		if got != owner {
			t.Errorf("the live role is deployed by %+v, want %+v", got, owner)
		}
	}

	// Each step starts from the cluster the one before it leaves.
	step := func(name string, run func(t *testing.T)) {
		t.Helper()
		if !t.Run(name, run) {
			t.FailNow()
		}
	}
	f := newFluxInstall(t, certificates)
	step("an unmarked role is left alone", func(t *testing.T) {
		addRule(t, widgets)
		f.deploy(t)
		expect(t, ownership.Owner{}, widgets)
	})
	step("the documented steps hand it over", func(t *testing.T) {
		kubectl(t, "label", "clusterrole", proposal.AgentReadRole, "helm.toolkit.fluxcd.io/name="+releaseName, "helm.toolkit.fluxcd.io/namespace="+releaseNamespace)
		f.request(t, "helmrelease/"+releaseName, "requestedAt", "forceAt")
		eventually(t, "the forced upgrade writes the role", 2*time.Minute, func() bool { return hasRule(t, readRule(certificates)) })
		f.waitDeployed(t)
		expect(t, flux, certificates)
	})
	step("an entry added in git reaches it", func(t *testing.T) {
		f.setExtraResources(t, certificates, applications)
		expect(t, flux, certificates, applications)
	})
	step("an in-cluster edit is reverted", func(t *testing.T) {
		addRule(t, widgets)
		f.request(t, "helmrelease/"+releaseName, "requestedAt")
		eventually(t, "Flux reverts the edit", 2*time.Minute, func() bool { return !hasRule(t, readRule(widgets)) })
		f.waitDeployed(t)
		expect(t, flux, certificates, applications)
	})
	step("a first install marks it", func(t *testing.T) {
		f.uninstall(t)()
		deleteIfPresent(t, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: proposal.AgentReadRole}})
		f.deploy(t)
		expect(t, flux, certificates, applications)
	})
}
