package source

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/githost"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	"github.com/kaddieorg/kaddie/pkg/tools/egress"
	mockhost "github.com/kaddieorg/kaddie/test/mocks/githost"
)

func newHosts(t *testing.T, host *mockhost.Host, kind githost.Kind) (hosts *Hosts, clients *int) {
	t.Helper()
	credentials := t.TempDir()
	if err := os.WriteFile(filepath.Join(credentials, "127.0.0.1"), []byte(mockhost.Token), 0o600); err != nil {
		t.Fatal(err)
	}
	declared := map[string]string{}
	if kind != "" {
		declared["127.0.0.1"] = string(kind)
	}
	kinds, err := githost.NewKinds(declared)
	if err != nil {
		t.Fatal(err)
	}
	clients = new(int)
	return NewHosts(gitrepo.NewCredentials(credentials, "kaddie-git-credentials"), kinds, func(u *url.URL) (*egress.Client, error) {
		*clients++
		return egress.New(egress.Config{URL: u, CA: host.CA(), AllowLoopback: true})
	}, 1<<20), clients
}

func setAdapter(t *testing.T, kind githost.Kind, a *adapter) {
	t.Helper()
	before, had := adapters[kind]
	t.Cleanup(func() {
		delete(adapters, kind)
		if had {
			adapters[kind] = before
		}
	})
	delete(adapters, kind)
	if a != nil {
		adapters[kind] = *a
	}
}

func repository(host *mockhost.Host) v1alpha1.Repository {
	return v1alpha1.Repository{Name: "infra", URL: host.URL + "/acme/infra.git", TargetBranch: "main"}
}

func TestOpen_AHostOfEachKind(t *testing.T) {
	for _, kind := range []githost.Kind{githost.Gitea, githost.GitHub, githost.GitLab} {
		t.Run(string(kind), func(t *testing.T) {
			host := mockhost.New(t)
			want := host.Repo(t, "acme/infra.git").Commit("a.txt", "one")
			hosts, _ := newHosts(t, host, kind)
			opened, err := hosts.Open(t.Context(), repository(host))
			if err != nil {
				t.Fatal(err)
			}
			if got, err := opened.Tip(context.Background(), "main"); err != nil || got != want {
				t.Errorf("Tip = %s, %v, want %s", got, err, want)
			}
		})
	}
}

func TestOpen_AHostThatIsNotSupportedIsSentNothing(t *testing.T) {
	setAdapter(t, githost.GitLab, nil)
	for name, kind := range map[string]githost.Kind{"no kind": "", "a kind without an adapter": githost.GitLab} {
		t.Run(name, func(t *testing.T) {
			host := mockhost.New(t)
			hosts, _ := newHosts(t, host, kind)
			_, err := hosts.Open(t.Context(), repository(host))
			var retry *Retry
			if !errors.As(err, &retry) || retry.Reason != HostNotSupported {
				t.Errorf("Open: %v, want %s", err, HostNotSupported)
			}
			if n := len(host.Requests()); n != 0 {
				t.Errorf("%d requests were sent", n)
			}
		})
	}
}

func TestOpen_AnAPIOnAnotherOrigin(t *testing.T) {
	host, api := mockhost.New(t), mockhost.New(t)
	apiOrigin, err := url.Parse(api.URL)
	if err != nil {
		t.Fatal(err)
	}
	var remote gitrepo.Remote
	setAdapter(t, githost.GitHub, &adapter{
		apiOrigin: func(*url.URL) *url.URL { return apiOrigin },
		open: func(r gitrepo.Remote) (githost.Repository, error) {
			remote = r
			return nil, nil
		},
	})
	hosts, clients := newHosts(t, host, githost.GitHub)
	for range 2 {
		if _, err := hosts.Open(t.Context(), repository(host)); err != nil {
			t.Fatal(err)
		}
	}
	if *clients != 2 {
		t.Errorf("%d clients were built for two origins", *clients)
	}
	req, err := http.NewRequest(http.MethodGet, api.URL+"/user", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := remote.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if got := api.Requests(); len(got) != 1 || !got[0].Authenticated {
		t.Errorf("the API received %+v", got)
	}
	if n := len(host.Requests()); n != 0 {
		t.Errorf("the repository's host received %d requests", n)
	}
}

func writeAppCredential(t *testing.T, hosts *Hosts) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	document, err := json.Marshal(map[string]string{"appID": "1", "privateKey": string(pem.EncodeToMemory(
		&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "127.0.0.1"), document, 0o600); err != nil {
		t.Fatal(err)
	}
	hosts.credentials = gitrepo.NewCredentials(dir, "kaddie-git-credentials")
}

func answerAsApp(host *mockhost.Host) {
	git := host.Config.Handler
	host.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/repos/acme/infra/installation":
			_, _ = io.WriteString(w, `{"id": 7}`)
		case "/api/v3/app/installations/7/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"token": "`+mockhost.Token+`", "expires_at": "2100-01-01T00:00:00Z"}`)
		default:
			git.ServeHTTP(w, r)
		}
	})
}

func TestOpen_AnAppCredentialReachesTheAdapterAsAToken(t *testing.T) {
	host := mockhost.New(t)
	answerAsApp(host)
	want := host.Repo(t, "acme/infra.git").Commit("a.txt", "one")
	var remote gitrepo.Remote
	setAdapter(t, githost.GitHub, &adapter{open: func(r gitrepo.Remote) (githost.Repository, error) {
		remote = r
		return nil, nil
	}})
	hosts, _ := newHosts(t, host, githost.GitHub)
	writeAppCredential(t, hosts)
	if err := hosts.Credential(repository(host).URL); err != nil {
		t.Errorf("Credential: %v", err)
	}
	if _, err := hosts.Open(t.Context(), repository(host)); err != nil {
		t.Fatal(err)
	}
	if remote.Credential.IsGitHubApp() {
		t.Fatal("the adapter got the app's credential")
	}
	if got, err := remote.Tip(t.Context(), "main"); err != nil || got != want {
		t.Errorf("Tip = %s, %v, want %s", got, err, want)
	}
}

func TestOpen_AnAppCredentialIsOnlyForGitHub(t *testing.T) {
	host := mockhost.New(t)
	hosts, _ := newHosts(t, host, githost.Gitea)
	writeAppCredential(t, hosts)
	_, err := hosts.Open(t.Context(), repository(host))
	var retry *Retry
	if !errors.As(err, &retry) || retry.Reason != CredentialRefused {
		t.Errorf("Open: %v, want %s", err, CredentialRefused)
	}
	if n := len(host.Requests()); n != 0 {
		t.Errorf("%d requests were sent", n)
	}
}
