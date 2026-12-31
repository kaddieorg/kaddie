// Command kaddie-git-adapter takes a Git proposal to its pull request. It
// renders the deploy paths that the proposal affects, before and after its
// edits, and records the difference in status.render (GitOps §8). Once an
// operator approved the proposal, it pushes the edits as one commit to a branch
// of their own and opens the pull request (GitOps §9).
//
// It has two entry points, one for each container of the pod. The controller
// holds the ServiceAccount token and the git credentials. render-sandbox runs
// Helm and Kustomize, and holds neither.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/client-go/rest"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/kaddieorg/kaddie/pkg/gitadapter"
	"github.com/kaddieorg/kaddie/pkg/render/sandbox"
	"github.com/kaddieorg/kaddie/pkg/version"
)

const (
	name = "kaddie-git-adapter"

	metricsAddress = ":9090"
	credentialsDir = "/var/run/secrets/kaddie/git" //nolint:gosec // G101: a directory, not a credential.
	// Both are on the volume that the two containers mount at /work.
	renderDir = "/work/render"
	pushDir   = "/work/push"
)

const (
	exitOK        = 0
	exitFailure   = 1
	exitBadConfig = 2
)

const (
	readHeaderTimeout = 10 * time.Second
	shutdownTimeout   = 5 * time.Second
)

func main() {
	sandbox.RunIfChild()
	os.Exit(run(os.Args[1:], os.Stderr))
}

func run(args []string, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if len(args) > 0 && args[0] == "render-sandbox" {
		return runSandbox(ctx, args[1:], stderr)
	}
	return runController(ctx, args, stderr)
}

func newLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				a.Key = "ts"
			}
			return a
		},
	}))
}

func runSandbox(ctx context.Context, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet(name+" render-sandbox", flag.ContinueOnError)
	fs.SetOutput(stderr)
	socket := fs.String("socket", "/run/render/sock", "path of the Unix socket to serve renders on")
	noNetwork := fs.Bool("no-network", true, "never fetch a chart or a base; there is no other mode")
	noPlugins := fs.Bool("no-plugins", true, "run no plugin unless a deploy path's extraArgs ask for it; there is no other mode")
	if err := fs.Parse(args); err != nil {
		return exitBadConfig
	}
	if !*noNetwork || !*noPlugins {
		fmt.Fprintln(stderr, name+" render-sandbox: --no-network and --no-plugins can't be turned off")
		return exitBadConfig
	}
	log := newLogger(stderr)
	log.Info("render-sandbox starting", "version", version.String(name))
	if err := sandbox.Serve(ctx, *socket); err != nil {
		log.Error("render-sandbox stopped", "error", err.Error())
		return exitFailure
	}
	return exitOK
}

func runController(ctx context.Context, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	configFile := fs.String("config", "/etc/kaddie-git-adapter/config.yaml", "path to config.yaml")
	leaderElect := fs.Bool("leader-elect", false, "elect a leader on the Lease; off, the process leads unconditionally")
	leaseName := fs.String("lease-name", "kaddie-git-adapter-leader", "name of the Lease in kaddie-system")
	gitSecret := fs.String("git-credentials-secret", "kaddie-git-credentials", "name of the Secret mounted at "+credentialsDir+", for messages")
	showVersion := fs.Bool("version", false, "print the version and exit")
	if err := fs.Parse(args); err != nil {
		return exitBadConfig
	}
	if *showVersion {
		fmt.Println(version.String(name))
		return exitOK
	}
	st, err := loadSettings(*configFile)
	if err != nil {
		fmt.Fprintln(stderr, name+":", err)
		return exitBadConfig
	}
	log := newLogger(stderr)
	// Without one, the cache of controller-runtime logs a stack trace instead.
	ctrllog.SetLogger(logr.FromSlogHandler(log.Handler()))
	cfg := gitadapter.Config{
		Render: st.Render, SandboxSocket: st.SandboxSocket, RecheckInterval: st.RecheckInterval, HostKinds: st.HostKinds,
		GitCredentialsDir: credentialsDir, GitCredentialsSecret: *gitSecret, RenderDir: renderDir, PushDir: pushDir, Log: log,
	}
	if *leaderElect {
		host, err := os.Hostname()
		if err != nil {
			log.Error(name+" stopped", "error", err.Error())
			return exitFailure
		}
		// A container that restarts in its pod is another holder.
		cfg.LeaseName, cfg.Identity = *leaseName, host+"_"+rand.String(8)
	}
	log.Info(name+" starting", "version", version.String(name), "leaderElect", *leaderElect, "identity", cfg.Identity)
	if err := serve(ctx, cfg); err != nil {
		log.Error(name+" stopped", "error", err.Error())
		return exitFailure
	}
	return exitOK
}

func serve(ctx context.Context, cfg gitadapter.Config) error {
	var err error
	if cfg.Rest, err = rest.InClusterConfig(); err != nil {
		return fmt.Errorf("in-cluster kube config: %w", err)
	}
	app, err := gitadapter.New(cfg)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	srv := &http.Server{Addr: metricsAddress, Handler: app.Handler(), ReadHeaderTimeout: readHeaderTimeout}
	listener := make(chan error, 1)
	go func() {
		defer cancel()
		if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			listener <- fmt.Errorf("metrics listener: %w", err)
		}
		close(listener)
	}()
	err = app.Run(ctx)
	down, stop := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer stop()
	_ = srv.Shutdown(down)
	return errors.Join(err, <-listener)
}
