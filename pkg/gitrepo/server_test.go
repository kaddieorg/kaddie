package gitrepo_test

import (
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	"github.com/kaddieorg/kaddie/pkg/tools/egress"
	"github.com/kaddieorg/kaddie/test/mocks/githost"
)

const token = githost.Token

type gitHost struct{ *githost.Host }

func newHost(t *testing.T) *gitHost {
	t.Helper()
	return &gitHost{githost.New(t)}
}

// remote is repository name on h, reached through an egress client that lets
// maxBody bytes of a response through.
func (h *gitHost) remote(t *testing.T, name string, maxBody int64) gitrepo.Remote {
	t.Helper()
	u, err := url.Parse(h.URL + "/" + name)
	if err != nil {
		t.Fatal(err)
	}
	c, err := egress.New(egress.Config{URL: u, ClusterDomain: "cluster.local", AllowLoopback: true, CA: h.CA()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.CloseIdleConnections)
	return gitrepo.Remote{URL: u, HTTP: c.HTTPClient(maxBody), Credential: credential(t, token)}
}

func credential(t *testing.T, value string) gitrepo.Credential {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "host"), value)
	c, err := gitrepo.NewCredentials(dir, "kaddie-git-credentials").For("host")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
