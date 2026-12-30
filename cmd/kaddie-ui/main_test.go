package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func startup(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var stderr bytes.Buffer
	return run(args, &stderr), stderr.String()
}

func TestRun_ExitCodes(t *testing.T) {
	t.Run("version", func(t *testing.T) {
		if code, _ := startup(t, "--version"); code != exitOK {
			t.Errorf("exit %d", code)
		}
	})
	t.Run("bad flag", func(t *testing.T) {
		if code, _ := startup(t, "--nope"); code != exitBadConfig {
			t.Errorf("exit %d", code)
		}
	})
	t.Run("missing config", func(t *testing.T) {
		code, msg := startup(t, "--config", filepath.Join(t.TempDir(), "absent.yaml"))
		if code != exitBadConfig || !strings.Contains(msg, "config") {
			t.Errorf("exit %d, stderr %q", code, msg)
		}
	})
	t.Run("missing client ID names the key", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(p, []byte("oidc:\n  issuer: https://i\nsessionsURL: https://s\ntoolsURL: https://t\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, msg := startup(t, "--config", p, "--kube-apiserver", "https://k")
		if code != exitBadConfig || !strings.Contains(msg, "oidc.clientID") {
			t.Errorf("exit %d, stderr %q", code, msg)
		}
	})
	t.Run("no kube-apiserver address", func(t *testing.T) {
		t.Setenv("KUBERNETES_SERVICE_HOST", "")
		p := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(p, []byte("oidc:\n  issuer: https://i\n  clientID: x\nsessionsURL: https://s\ntoolsURL: https://t\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, msg := startup(t, "--config", p)
		if code != exitBadConfig || !strings.Contains(msg, "--kube-apiserver") {
			t.Errorf("exit %d, stderr %q", code, msg)
		}
	})
}

func TestEmbeddedSPAHasAnIndex(t *testing.T) {
	b, err := distFS.ReadFile("dist/index.html")
	if err != nil || len(b) == 0 {
		t.Fatalf("dist/index.html: %v", err)
	}
}
