//go:build e2e

package e2e

import (
	"encoding/base64"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kaddieorg/kaddie/pkg/agent"
	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

// installGitTools installs the chart with kaddie-tools alone and returns its
// caller.
func installGitTools(t *testing.T) *repoTools {
	t.Helper()
	repo, digest := splitImage(t, toolsImageEnv)
	restoreChart(t)
	caPEM := installTools(t, repo, digest)
	ensureEnabledSREConfig(t)
	return &repoTools{toolsCaller: newToolsCaller(t, []byte(caPEM))}
}

// TestGT22_ProposedRepositoryIsRegisteredWithoutARestart: the agent proposes
// a repository in a run, an operator executes the proposal in kaddie-ui, and
// the running kaddie-tools reads the repository from Gitea. A reconciler's
// mark on SREConfig refuses nothing: the agent is told which application it is.
func TestGT22_ProposedRepositoryIsRegisteredWithoutARestart(t *testing.T) {
	g := startGitea(t)
	tips := map[string]string{
		"infra": g.repository(t, "infra", newFile("deploy/app.yaml", "kind: Deployment\n")),
		"apps":  g.repository(t, "apps", newFile("web/web.yaml", "kind: Service\n")),
	}
	g.giveCredentials(t)
	st := installUIStack(t)
	pauseTriggersSoExecuteResumesNoRun(t)
	t.Cleanup(func() {
		updateSREConfig(t, func(c *v1.SREConfig) {
			delete(c.Annotations, "argocd.argoproj.io/tracking-id")
			c.Spec.TriggersPaused = false
		})
	})
	registerRepositories(t)
	tools := &repoTools{toolsCaller: newToolsCaller(t, st.caPEM)}
	restarts := toolsPodRestarts(t)

	// proposeAndExecute returns what the agent's tool call returned.
	proposeAndExecute := func(t *testing.T, name string, path v1.DeployPath) string {
		t.Helper()
		body, err := json.Marshal([]map[string]any{{"op": "add", "path": "/spec/repositories/-", "value": g.entry(name, path)}})
		if err != nil {
			t.Fatal(err)
		}
		st.mock.push(t,
			callStep("I can't read that repository yet.", use("toolu_gt22_"+name, "propose", map[string]any{
				"requests": []v1.RequestFields{{Verb: v1.RequestVerbPatch, APIVersion: "kaddie.org/v1alpha1", Resource: "sreconfigs", Name: v1.SREConfigName,
					PatchType: v1.PatchTypeJSONPatch, Body: string(body)}},
				"justification": "The Deployment is declared in this repository.",
			})),
			textStep("I proposed the repository."),
		)
		sid, _ := st.startSession(t, "Register the repository "+name+".")
		v := st.waitRunEnded(t, sid, 4*time.Minute)
		res := resultsByCall(t, v)["toolu_gt22_"+name]
		created := v.of(session.TypeProposalCreated)
		if res.Outcome != session.ToolOutcomeOk || len(created) != 1 {
			t.Fatalf("propose = %+v with %d proposals", res, len(created))
		}
		proposal := dataOf[session.ProposalCreatedData](t, created[0]).Name
		t.Cleanup(func() {
			deleteIfPresent(t, &v1.SREProposal{ObjectMeta: metav1.ObjectMeta{Name: proposal, Namespace: systemNamespace}})
		})
		if got := tools.row(t, name); got != (repoRow{}) {
			t.Fatalf("registered before anyone executed the proposal: %+v", got)
		}

		operator := st.operatorToken(t)
		pv := st.preview(t, operator, proposal)
		if pv.HighRisk || len(pv.Requests) != 1 {
			t.Fatalf("preview: high risk %v for %+v, %d requests", pv.HighRisk, pv.Reasons, len(pv.Requests))
		}
		st.execute(t, operator, proposal, confirmed(pv, false))
		if ex := storedProposal(t, proposal).Status.Execution; ex == nil || ex.Phase != "Executed" || ex.ActedBy != oidcInfo.UsernamePrefix+operatorEmail {
			t.Fatalf("status.execution = %+v", ex)
		}
		if got, want := tools.row(t, name), (repoRow{Name: name, Credential: true, TipReadable: true, TipSHA: tips[name]}); got != want {
			t.Errorf("list_repositories has %+v, want %+v", got, want)
		}
		return res.Content
	}

	t.Run("an unmarked SREConfig", func(t *testing.T) {
		msg := proposeAndExecute(t, "infra", v1.DeployPath{Name: "app", Path: "deploy", Tool: "Plain"})
		if strings.Contains(msg, "from git") {
			t.Errorf("the agent was told %q", msg)
		}
		if got := tools.must(t, readRepoFile, inRepo("infra", "deploy/app.yaml")); got != "kind: Deployment\n" {
			t.Errorf("read_repo_file = %q", got)
		}
	})

	t.Run("an SREConfig that Argo CD deploys", func(t *testing.T) {
		updateSREConfig(t, func(c *v1.SREConfig) {
			if c.Annotations == nil {
				c.Annotations = map[string]string{}
			}
			c.Annotations["argocd.argoproj.io/tracking-id"] = "platform:kaddie.org/SREConfig:kaddie-system/default"
		})
		msg := proposeAndExecute(t, "apps", v1.DeployPath{Name: "web", Path: "web", Tool: "Plain"})
		if !strings.Contains(msg, "Argo CD application `platform` deploys SREConfig/default from git") {
			t.Errorf("the agent was told %q, want the application named", msg)
		}
	})

	if now := toolsPodRestarts(t); !maps.Equal(restarts, now) {
		t.Errorf("kaddie-tools restarted: pods %v, were %v", now, restarts)
	}
}

// TestGT23_CredentialsSecretComesAndGoesWithoutARestart: kaddie-tools runs
// without the Secret, and reads a private repository of Gitea from when the
// kubelet mounts the host's key until it is gone.
func TestGT23_CredentialsSecretComesAndGoesWithoutARestart(t *testing.T) {
	g := startGitea(t)
	tip := g.repository(t, "infra", newFile("app.yaml", "replicas: 2\n"))
	deleteIfPresent(t, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: gitCredentials, Namespace: systemNamespace}})
	tools := installGitTools(t)
	registerRepositories(t, g.entry("infra"))
	pod := runningPod(t, toolsService)
	restarts := toolsPodRestarts(t)

	noCredential := func(t *testing.T) {
		t.Helper()
		if got, want := tools.row(t, "infra"), (repoRow{Name: "infra", Reason: api.ReasonNoGitCredential}); got != want {
			t.Errorf("list_repositories has %+v, want %+v", got, want)
		}
		tools.refused(t, readRepoFile, inRepo("infra", "app.yaml"), api.ReasonNoGitCredential)
		tools.refused(t, listRepoFiles, inRepo("infra", ""), api.ReasonNoGitCredential)
	}
	noCredential(t)

	g.giveCredentials(t)
	waitFor(t, 4*time.Minute, "the new key to make the repository readable", func() bool {
		return tools.row(t, "infra").Credential
	})
	if got, want := tools.row(t, "infra"), (repoRow{Name: "infra", Credential: true, TipReadable: true, TipSHA: tip}); got != want {
		t.Errorf("list_repositories has %+v, want %+v", got, want)
	}
	if got := tools.must(t, readRepoFile, inRepo("infra", "app.yaml")); got != "replicas: 2\n" {
		t.Errorf("read_repo_file = %q", got)
	}

	deleteIfPresent(t, g.credentials())
	waitFor(t, 4*time.Minute, "the removed key to stop reads", func() bool {
		return !tools.row(t, "infra").Credential
	})
	noCredential(t)

	if now := runningPod(t, toolsService); now.UID != pod.UID || !maps.Equal(toolsPodRestarts(t), restarts) {
		t.Errorf("kaddie-tools is pod %s with restarts %v, was %s with %v", now.UID, toolsPodRestarts(t), pod.UID, restarts)
	}
}

// TestGT29_EncryptedFilesAreListedAndNeverReturned: a SOPS file and a
// git-crypt file show in a listing, and reading one answers with neither its
// encrypted nor its plain parts.
func TestGT29_EncryptedFilesAreListedAndNeverReturned(t *testing.T) {
	const (
		sopsValue = "ENC[AES256_GCM,data:c29wc21hcmtlcg==,iv:aXY=,tag:dGFn,type:str]"
		sopsKey   = "sops_marker_password"
		crypted   = "gitcrypt-marker"
	)
	g := startGitea(t)
	g.repository(t, "infra",
		newFile("plain.yaml", "kind: Deployment\n"),
		newFile("secret.enc.yaml", "kind: Secret\nstringData:\n  "+sopsKey+": "+sopsValue+"\nsops:\n  mac: "+sopsValue+"\n  version: 3.9.0\n"),
		newFile("crypted.key", "\x00GITCRYPT\x00"+crypted))
	g.giveCredentials(t)
	tools := installGitTools(t)
	registerRepositories(t, g.entry("infra"))

	_, got := tools.files(t, "infra")
	if want := map[string]gitrepo.Kind{"README.md": "file", "plain.yaml": "file", "secret.enc.yaml": "file", "crypted.key": "file"}; !maps.Equal(got, want) {
		t.Errorf("list_repo_files = %v, want %v", got, want)
	}
	if got := tools.must(t, readRepoFile, inRepo("infra", "plain.yaml")); got != "kind: Deployment\n" {
		t.Errorf("a plain file reads %q", got)
	}
	tools.refused(t, readRepoFile, inRepo("infra", "secret.enc.yaml"), api.ReasonUnsupportedContentType)
	tools.refused(t, readRepoFile, inRepo("infra", "crypted.key"), api.ReasonUnsupportedContentType)
	tools.holdNone(t, "ENC[", sopsKey, crypted, "GITCRYPT")
}

// TestGT30_RepositoryToolsReadOnlyTheRegisteredTipAndTheAgentNeverReachesTheHost:
// the token can read a second branch, an older commit and an unregistered
// repository, and no tool returns any of them. In an agent run that reads the
// repository, kaddie-tools connects to Gitea and the agent pod doesn't, and
// nothing the agent pod holds has the credential.
func TestGT30_RepositoryToolsReadOnlyTheRegisteredTipAndTheAgentNeverReachesTheHost(t *testing.T) {
	const (
		oldText    = "marker-of-the-older-commit"
		branchText = "marker-of-the-other-branch"
		hiddenText = "marker-of-the-unregistered-repository"
	)
	g := startGitea(t)
	old := g.repository(t, "infra", newFile("app.yaml", "# "+oldText+"\n"), newFile("removed.yaml", "# "+oldText+"\n"))
	g.commit(t, "infra", "side", newFile("side.yaml", "# "+branchText+"\n"))
	change := newFile("app.yaml", "replicas: 2\n")
	change.Operation, change.SHA = "update", g.blob(t, "infra", "app.yaml")
	tip := g.commit(t, "infra", "main", change, gitFile{Operation: "delete", Path: "removed.yaml", SHA: g.blob(t, "infra", "removed.yaml")})
	g.repository(t, "hidden", newFile("app.yaml", "# "+hiddenText+"\n"))
	for _, c := range []struct{ repository, ref, path, marker string }{
		{"infra", old, "app.yaml", oldText}, {"infra", old, "removed.yaml", oldText},
		{"infra", "side", "side.yaml", branchText}, {"hidden", "main", "app.yaml", hiddenText},
	} {
		if got := g.tokenReads(t, c.repository, c.ref, c.path); !strings.Contains(got, c.marker) {
			t.Fatalf("%s at %s of %s holds %q: the refusals below would prove nothing", c.path, c.ref, c.repository, got)
		}
	}
	g.giveCredentials(t)
	st := installAgentStack(t)
	registerRepositories(t, g.entry("infra", v1.DeployPath{Name: "app", Path: ".", Tool: "Plain"}))
	tools := &repoTools{toolsCaller: newToolsCaller(t, st.caPEM)}

	t.Run("an agent run reaches the host through kaddie-tools only", func(t *testing.T) {
		st.mock.push(t,
			callStep("Reading the repository.",
				use("toolu_gt30_repos", "list_repositories", map[string]any{}),
				use("toolu_gt30_paths", "get_resource", map[string]any{"kind": "SREConfig", "name": v1.SREConfigName}),
				use("toolu_gt30_files", listRepoFiles, inRepo("infra", "")),
				use("toolu_gt30_read", readRepoFile, inRepo("infra", "app.yaml"))),
			textStep("It runs two replicas."),
		)
		agentIP, toolsIP := podIP(t, agentDeployment), podIP(t, toolsService)
		agentWatch, toolsWatch := watchEgress(t, agentIP), watchEgress(t, toolsIP)
		sid, _ := st.startSession(t, "How many replicas does the repository declare?")
		v := st.waitRunEnded(t, sid, 4*time.Minute)
		fromAgent, fromTools := agentWatch.stop(t, agentIP), toolsWatch.stop(t, toolsIP)

		if last := v.Summary.LastRun; last.Outcome != session.OutcomeCompleted || last.Reason != agent.ReasonDone {
			t.Errorf("the run ended %s/%s", last.Outcome, last.Reason)
		}
		res := resultsByCall(t, v)
		for _, id := range []string{"toolu_gt30_repos", "toolu_gt30_paths", "toolu_gt30_files", "toolu_gt30_read"} {
			if res[id].Outcome != session.ToolOutcomeOk {
				t.Errorf("%s = %+v", id, res[id])
			}
		}
		if got := res["toolu_gt30_read"].Content; !strings.Contains(got, "replicas: 2") {
			t.Errorf("the agent read %q", got)
		}

		host := clusterIP(t, g.namespace, giteaService)
		if !fromTools[flow{"tcp", host, "3000"}] {
			t.Errorf("the capture missed kaddie-tools' connection to Gitea, so it proves nothing about the agent; saw %v", keys(fromTools))
		}
		agentOnlyTalksTo(t, fromAgent, clusterIP(t, systemNamespace, mockService))

		basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + g.token))
		if !strings.Contains(scanContainer(t, containerPID(t, toolsService), "-o", []string{g.token}), g.token) {
			t.Error("the scan doesn't find the credential in kaddie-tools, so its absence from the agent proves nothing")
		}
		checkAgentHoldsNone(t, []string{g.token, basic})
		llm := strings.Join(st.mock.state(t).bodies(), "\n")
		for _, m := range []string{g.token, basic, oldText, branchText, hiddenText} {
			if strings.Contains(llm, m) || strings.Contains(v.Raw, m) {
				t.Error("an LLM request or the transcript holds the credential or a marker")
			}
		}
	})

	t.Run("no tool returns history, another branch or an unregistered repository", func(t *testing.T) {
		if got, want := tools.row(t, "infra"), (repoRow{Name: "infra", Credential: true, TipReadable: true, TipSHA: tip}); got != want {
			t.Errorf("list_repositories has %+v, want %+v", got, want)
		}
		sha, got := tools.files(t, "infra")
		if want := map[string]gitrepo.Kind{"README.md": "file", "app.yaml": "file"}; sha != tip || !maps.Equal(got, want) {
			t.Errorf("list_repo_files = %v at %s, want %v at %s", got, sha, want, tip)
		}
		for _, path := range slices.Sorted(maps.Keys(got)) {
			tools.must(t, readRepoFile, inRepo("infra", path))
		}
		tools.refused(t, readRepoFile, inRepo("infra", "removed.yaml"), api.ReasonNotFound)
		tools.refused(t, readRepoFile, inRepo("infra", "side.yaml"), api.ReasonNotFound)
		for _, ref := range []string{"side", old} {
			withRef := inRepo("infra", "app.yaml")
			withRef["ref"] = ref
			tools.refused(t, readRepoFile, withRef, api.ReasonInvalidArguments)
			tools.refused(t, readRepoFile, inRepo("infra@"+ref, "app.yaml"), api.ReasonRepositoryNotRegistered)
		}
		for _, repository := range []string{"hidden", giteaUser + "/hidden"} {
			tools.refused(t, readRepoFile, inRepo(repository, "app.yaml"), api.ReasonRepositoryNotRegistered)
			tools.refused(t, listRepoFiles, inRepo(repository, ""), api.ReasonRepositoryNotRegistered)
		}
		tools.holdNone(t, oldText, branchText, hiddenText)
	})
}
