package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/kaddieorg/kaddie/pkg/sessions/ha"
	"github.com/kaddieorg/kaddie/pkg/sessions/server"
	"github.com/kaddieorg/kaddie/pkg/version"
)

const (
	probePort = 9090
	tlsDir    = "/var/run/secrets/kaddie/tls"
)

const (
	exitOK        = 0
	exitFailure   = 1
	exitBadConfig = 2
)

func main() { os.Exit(run(os.Args[1:], os.Stderr)) }

type flags struct {
	config      string
	leaderElect bool
	leaseName   string
}

func run(args []string, stderr io.Writer) int {
	var f flags
	fs := flag.NewFlagSet("kaddie-sessions", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&f.config, "config", "/etc/kaddie-sessions/config.yaml", "path to config.yaml")
	fs.BoolVar(&f.leaderElect, "leader-elect", false, "elect a leader on the Lease; off, the process leads unconditionally (tests)")
	fs.StringVar(&f.leaseName, "lease-name", "kaddie-sessions-leader", "name of the Lease in kaddie-system")
	showVersion := fs.Bool("version", false, "print the version and exit")
	if err := fs.Parse(args); err != nil {
		return exitBadConfig
	}
	if *showVersion {
		fmt.Println(version.String("kaddie-sessions"))
		return exitOK
	}

	st, err := loadSettings(f.config)
	if err != nil {
		fmt.Fprintln(stderr, "kaddie-sessions:", err)
		return exitBadConfig
	}
	log := slog.New(slog.NewJSONHandler(stderr, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				a.Key = "ts"
			}
			return a
		},
	}))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if err := serve(ctx, st, f, log); err != nil {
		log.Error("kaddie-sessions stopped", "error", err.Error())
		return exitFailure
	}
	return exitOK
}

func serve(ctx context.Context, st *settings, f flags, log *slog.Logger) error {
	identity := "unelected"
	if f.leaderElect {
		pod, ip := os.Getenv("POD_NAME"), os.Getenv("POD_IP")
		if pod == "" || ip == "" {
			return fmt.Errorf("--leader-elect needs POD_NAME and POD_IP")
		}
		identity = ha.Identity(pod, ip)
	}
	deps, closeDeps, err := buildDeps(ctx, st, log)
	if err != nil {
		return err
	}
	defer closeDeps()
	deps.Exit = func(error) { os.Exit(exitFailure) }

	app, err := server.NewApp(server.AppConfig{
		ElectLeader: f.leaderElect, LeaseName: f.leaseName, Identity: identity,
		LeaseDuration: st.LeaseDuration, RenewDeadline: st.RenewDeadline, RetryPeriod: st.RetryPeriod,
		ClaimMaxWait: st.ClaimMaxWait, DedupeWindow: st.DedupeWindow,
		TokenReviewTTL: st.TokenReviewTTL, AccessReviewTTL: st.AccessReviewTTL,
		MaxAttempts: st.MaxAttempts, LeaseSeconds: st.LeaseSeconds,
		MaxConcurrentRuns: st.MaxConcurrentRuns, MaxTriggerRunsPerDay: st.MaxTriggerRunsPerDay, StartsPerHour: st.StartsPerHour,
		RetentionDays: st.RetentionDays, RetentionInterval: st.RetentionInterval,
		ProposalRetention: st.ProposalRetention, ProposalExpiry: st.ProposalExpiry,
		Read: st.Read, Triggers: st.Triggers,
	}, deps)
	if err != nil {
		return err
	}
	log.Info("kaddie-sessions starting", "version", version.String("kaddie-sessions"), "leaderElect", f.leaderElect, "identity", identity)
	return app.Run(ctx)
}

func listen(port int) (net.Listener, error) {
	return net.Listen("tcp", net.JoinHostPort("", strconv.Itoa(port)))
}

const dialTimeout = 2 * time.Minute
