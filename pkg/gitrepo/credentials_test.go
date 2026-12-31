package gitrepo_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/gitrepo"
)

func TestCredentials_AreReadOnEveryUse(t *testing.T) {
	const host = "git.example.com"
	dir := filepath.Join(t.TempDir(), "git")
	key := filepath.Join(dir, host)
	c := gitrepo.NewCredentials(dir, "kaddie-git-credentials")
	missing := func(when string) {
		t.Helper()
		if _, err := c.For(host); !errors.Is(err, gitrepo.ErrNoCredential) {
			t.Errorf("%s: err = %v, want ErrNoCredential", when, err)
		}
	}
	fingerprint := func(when string) string {
		t.Helper()
		got, err := c.For(host)
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		return got.Fingerprint()
	}

	missing("no volume")
	writeFile(t, filepath.Join(dir, "other.example.com"), "other")
	missing("no key")
	writeFile(t, key, " \n")
	missing("empty key")
	writeFile(t, key, "one\n")
	first := fingerprint("key added")
	if upper, err := c.For("Git.Example.COM"); err != nil || upper.Fingerprint() != first {
		t.Errorf("the host in upper case: %v", err)
	}
	writeFile(t, key, "two")
	if fingerprint("key changed") == first {
		t.Error("the changed key has the old fingerprint")
	}
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	missing("key removed")
}

// The kubelet mounts a Secret as links to files in a directory it swaps.
func TestCredentials_ReadsTheKubeletsLayout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("making symlinks needs a privilege on Windows")
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "..2026_01_01", "git.example.com"), "one")
	for link, target := range map[string]string{"..data": "..2026_01_01", "git.example.com": "..data/git.example.com"} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	c := gitrepo.NewCredentials(dir, "kaddie-git-credentials")
	if _, err := c.For("git.example.com"); err != nil {
		t.Error(err)
	}
	if _, err := c.For("..data"); !errors.Is(err, gitrepo.ErrNoCredential) {
		t.Errorf("..data: err = %v, want ErrNoCredential", err)
	}
}

func TestCredentials_RefusesOtherKeysAndAppDocuments(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "sub", "host"), "x")
	writeFile(t, filepath.Join(dir, "app.example.com"), `{"appId": 1}`)
	writeFile(t, filepath.Join(filepath.Dir(dir), "outside"), "x")
	c := gitrepo.NewCredentials(dir, "kaddie-git-credentials")
	for _, host := range []string{"", ".", "..", "../outside", "sub/host", `sub\host`, "::1"} {
		if _, err := c.For(host); !errors.Is(err, gitrepo.ErrNoCredential) {
			t.Errorf("For(%q): err = %v, want ErrNoCredential", host, err)
		}
	}
	if _, err := c.For("app.example.com"); !errors.Is(err, gitrepo.ErrAppCredential) {
		t.Errorf("app document: err = %v, want ErrAppCredential", err)
	}
}

func TestCredential_NeverPrintsItsValue(t *testing.T) {
	c := credential(t, "hunter2")
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
		if got := fmt.Sprintf(verb, c); !strings.Contains(got, "[redacted]") {
			t.Errorf("%s prints %s", verb, got)
		}
		if got := fmt.Sprintf(verb, gitrepo.Remote{Credential: c}); strings.Contains(got, "hunter2") {
			t.Errorf("%s of a Remote prints %s", verb, got)
		}
	}
}
