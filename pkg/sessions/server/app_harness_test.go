package server_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/sessions/journal/journaltest"
	"github.com/kaddieorg/kaddie/pkg/sessions/server"
	"github.com/kaddieorg/kaddie/pkg/sessionstore"
	"github.com/kaddieorg/kaddie/pkg/sessionstore/grpcstore"
)

func (e *env) world() {
	e.kubeOnce.Do(func() {
		scheme := runtime.NewScheme()
		if err := v1alpha1.AddToScheme(scheme); err != nil {
			e.t.Fatal(err)
		}
		e.control = fakeclient.NewClientBuilder().WithScheme(scheme).WithObjects(
			&v1alpha1.SREConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}, Spec: v1alpha1.SREConfigSpec{Mode: v1alpha1.ModeEnabled}},
		).Build()
		e.kube = fake.NewClientset()
		e.kube.PrependReactor("update", "leases", func(clienttesting.Action) (bool, runtime.Object, error) {
			if e.leaseFail.Load() {
				return true, nil, errors.New("apiserver unreachable")
			}
			return false, nil, nil
		})

		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			e.t.Fatal(err)
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "kaddie-sessions"},
			NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, BasicConstraintsValid: true, IsCA: true,
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
		if err != nil {
			e.t.Fatal(err)
		}
		leaf, _ := x509.ParseCertificate(der)
		e.cert = tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
		e.pool = x509.NewCertPool()
		e.pool.AddCert(leaf)
	})
}

func (e *env) setMode(m v1alpha1.Mode) {
	e.t.Helper()
	e.world()
	var cfg v1alpha1.SREConfig
	if err := e.control.Get(context.Background(), client.ObjectKey{Name: "default"}, &cfg); err != nil {
		e.t.Fatal(err)
	}
	cfg.Spec.Mode = m
	if err := e.control.Update(context.Background(), &cfg); err != nil {
		e.t.Fatal(err)
	}
}

type appOpts struct {
	elect         bool
	identity      string
	drainDelay    time.Duration
	appendTimeout time.Duration
	wrapStore     func(sessionstore.Store) sessionstore.Store
	wrapControl   func(client.WithWatch) client.WithWatch
	wrapAPI       func(net.Listener) net.Listener
	exit          func(error)
	config        func(*server.AppConfig)
}

type appInstance struct {
	*instance
	app      *server.App
	probeURL string
	cancel   context.CancelFunc
	finished chan struct{}
	err      error
	exits    chan error
}

func (e *env) startApp(opts ...func(*appOpts)) *appInstance {
	e.t.Helper()
	e.world()
	o := appOpts{identity: "static", drainDelay: 100 * time.Millisecond, appendTimeout: 10 * time.Second}
	for _, f := range opts {
		f(&o)
	}
	ctx, cancelDial := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelDial()
	grpcClient, err := grpcstore.Dial(ctx, e.socket)
	if err != nil {
		e.t.Fatalf("dial store: %v", err)
	}
	in := &instance{t: e.t, env: e, client: grpcClient, Store: journaltest.Wrap(grpcClient), Logs: &syncBuffer{}}
	var store sessionstore.Store = in.Store
	if o.wrapStore != nil {
		store = o.wrapStore(store)
	}
	log := slog.New(slog.NewJSONHandler(in.Logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	apiL, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		e.t.Fatal(err)
	}
	probeL, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		e.t.Fatal(err)
	}
	baseURL := "https://" + apiL.Addr().String()
	if o.wrapAPI != nil {
		apiL = o.wrapAPI(apiL)
	}
	a := &appInstance{instance: in, probeURL: "http://" + probeL.Addr().String(), finished: make(chan struct{}), exits: make(chan error, 4)}
	control := e.control
	if o.wrapControl != nil {
		control = o.wrapControl(control)
	}
	cfg := server.AppConfig{
		ElectLeader: o.elect, LeaseName: "kaddie-sessions-leader", Identity: o.identity,
		LeaseDuration: 3 * time.Second, RenewDeadline: 2 * time.Second, RetryPeriod: 200 * time.Millisecond,
		ClaimMaxWait: 30 * time.Second, DedupeWindow: 10 * time.Minute, TokenReviewTTL: time.Minute, AccessReviewTTL: time.Second,
		MaxAttempts: 3, LeaseSeconds: 60, MaxConcurrentRuns: 8,
		AppendTimeout: o.appendTimeout, SummaryInterval: 20 * time.Millisecond,
		DrainDelay: o.drainDelay, InflightTimeout: 5 * time.Second,
	}
	if o.config != nil {
		o.config(&cfg)
	}
	app, err := server.NewApp(cfg, server.Deps{
		Store: store, Kube: e.kube, Control: control,
		TokenReviewer: e.review, AccessReviewer: e.access,
		Registry: prometheus.NewRegistry(),
		API:      apiL, TLS: &tls.Config{Certificates: []tls.Certificate{e.cert}, MinVersion: tls.VersionTLS12},
		Probe: probeL, Log: log, Now: e.clock.Now,
		Exit: func(err error) {
			if o.exit != nil {
				o.exit(err)
			}
			a.exits <- err
		},
	})
	if err != nil {
		e.t.Fatal(err)
	}
	a.app = app
	in.S, in.J, in.Life = app.Scheduler(), app.Journal(), app.Lifecycle()
	in.base = baseURL
	in.http = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: e.pool}}, Timeout: 60 * time.Second}

	runCtx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	go func() { a.err = app.Run(runCtx); close(a.finished) }()
	e.t.Cleanup(func() {
		cancel()
		_ = a.wait()
		grpcClient.Close()
	})
	return a
}

func (a *appInstance) probe(path string) int {
	a.t.Helper()
	res, err := http.Get(a.probeURL + path)
	if err != nil {
		a.t.Fatalf("GET %s: %v", path, err)
	}
	res.Body.Close()
	return res.StatusCode
}

func (a *appInstance) waitReady() {
	a.t.Helper()
	waitUntil(a.t, "readyz", func() bool {
		res, err := http.Get(a.probeURL + "/readyz")
		if err != nil {
			return false
		}
		_, _ = io.Copy(io.Discard, res.Body)
		res.Body.Close()
		return res.StatusCode == http.StatusOK
	})
}

func waitUntil(t testing.TB, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func (a *appInstance) exited() (error, bool) {
	select {
	case err := <-a.exits:
		return err, true
	default:
		return nil, false
	}
}

func (a *appInstance) wait() error {
	select {
	case <-a.finished:
	case <-time.After(15 * time.Second):
		a.t.Error("app did not stop")
	}
	return a.err
}

func (a *appInstance) kill() error {
	a.app.Kill()
	return a.wait()
}
