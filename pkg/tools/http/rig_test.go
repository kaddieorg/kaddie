package http_test

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	"github.com/kaddieorg/kaddie/pkg/tools/config"
	"github.com/kaddieorg/kaddie/pkg/tools/egress"
	httpsource "github.com/kaddieorg/kaddie/pkg/tools/http"
	"github.com/kaddieorg/kaddie/pkg/tools/registry"
)

// seen is one request as the test server received it.
type seen struct {
	host   string
	uri    string
	path   string
	query  url.Values
	header http.Header
}

// rig is a registry serving one config through the real http source type,
// against a TLS test server that records every request.
type rig struct {
	t    *testing.T
	srv  *httptest.Server
	dir  string
	reg  *registry.Registry
	logs *syncBuffer

	mu      sync.Mutex
	got     []seen
	respond http.HandlerFunc
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func jsonReply(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
}

// newServer starts the recording test server; respond answers each request.
func newServer(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, dir: mountRoot(t), logs: &syncBuffer{}, respond: jsonReply(`{"ok":true}`)}
	r.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		r.got = append(r.got, seen{host: req.Host, uri: req.RequestURI, path: req.URL.EscapedPath(), query: req.URL.Query(), header: req.Header.Clone()})
		respond := r.respond
		r.mu.Unlock()
		respond(w, req)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

// newRig starts the server, then the registry on doc, a config.yaml where %[1]s
// is the server's URL and %[2]s a directory for Secrets.
func newRig(t *testing.T, doc string) *rig {
	t.Helper()
	r := newServer(t)
	r.load(fmt.Sprintf(doc, r.srv.URL, r.dir))
	return r
}

func (r *rig) load(doc string) {
	r.t.Helper()
	cfg, err := config.Parse([]byte(doc))
	if err != nil {
		r.t.Fatalf("config: %v\n%s", err, doc)
	}
	cfg.Sources = slices.DeleteFunc(cfg.Sources, func(s config.Source) bool { return s.Type == config.TypeGit })
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: r.srv.Certificate().Raw})
	r.reg, err = registry.New(registry.Options{
		File:  &config.File{Config: cfg},
		Types: registry.Factories{config.TypeHTTP: httpsource.New},
		Log:   slog.New(slog.NewJSONHandler(r.logs, nil)),
		NewClient: func(c egress.Config) (*egress.Client, error) {
			c.AllowLoopback, c.CA = true, ca
			return egress.New(c)
		},
	})
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) setRespond(h http.HandlerFunc) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.respond = h
}

// requests are the requests the server has received, oldest first.
func (r *rig) requests() []seen {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]seen{}, r.got...)
}

func (r *rig) last() seen {
	r.t.Helper()
	got := r.requests()
	if len(got) == 0 {
		r.t.Fatal("the server received no request")
	}
	return got[len(got)-1]
}

// call runs a tool as the server does: validate the arguments against the
// entry's schema, then call its handler.
func (r *rig) call(t *testing.T, wire, args string) (catalog.Result, error) {
	t.Helper()
	e, err := r.reg.Store().Resolve(wire)
	if err != nil {
		t.Fatalf("%s: %v", wire, err)
	}
	if err := e.Schema.Validate(json.RawMessage(args), e.MaxArgumentBytes); err != nil {
		return catalog.Result{}, err
	}
	return e.Handle(context.Background(), catalog.Call{Session: "s", Run: "r", Args: json.RawMessage(args)})
}

func (r *rig) mustCall(t *testing.T, wire, args string) catalog.Result {
	t.Helper()
	res, err := r.call(t, wire, args)
	if err != nil {
		t.Fatalf("%s %s: %v", wire, args, err)
	}
	return res
}

// apiError is err as the *api.Error the server would send.
func apiError(t *testing.T, err error) *api.Error {
	t.Helper()
	var ae *api.Error
	if !errors.As(err, &ae) {
		t.Fatalf("err = %v (%T), want an *api.Error", err, err)
	}
	return ae
}

func mountSecret(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for k, v := range files {
		if err := os.WriteFile(filepath.Join(dir, k), []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func contains(s string, subs ...string) bool {
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			return false
		}
	}
	return true
}
