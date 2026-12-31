// Command kaddie-tools is the broker through which kaddie-agent reads the
// cluster. It serves the tool catalog over HTTPS, runs the built-in read tools
// with its own identity, redacts every result and attributes every read
// (kaddie-tools tab).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/kaddieorg/kaddie/pkg/redact"
	"github.com/kaddieorg/kaddie/pkg/servingcert"
	"github.com/kaddieorg/kaddie/pkg/tools/config"
	"github.com/kaddieorg/kaddie/pkg/version"
)

const (
	exitOK        = 0
	exitFailure   = 1
	exitBadConfig = 2
)

const (
	defaultKeyFile = "/var/run/secrets/kaddie/redaction/hmacKey"
	defaultTLSDir  = "/var/run/secrets/kaddie/tls"

	defaultGitCredentialsDir = "/var/run/secrets/kaddie/git" //nolint:gosec // G101: a directory, not a credential.
	defaultGitCacheDir       = "/var/cache/kaddie-tools/git"
	defaultGitCacheSize      = "1Gi"
)

// keyHelp tells the installer which Secret holds the key and how to create
// it (implementation plan decision 14).
const keyHelp = `kaddie-tools: the key is the hmacKey entry of the Secret kaddie-redaction-key in kaddie-system. Create it with:
  kubectl -n kaddie-system create secret generic kaddie-redaction-key --from-literal=hmacKey="$(openssl rand -base64 32)"`

const tlsHelp = `kaddie-tools: the serving certificate is the tls.crt and tls.key of the Secret kaddie-tools-tls in kaddie-system. The chart's Certificate kaddie-tools-tls creates it through cert-manager. Check it with:
  kubectl -n kaddie-system get certificate kaddie-tools-tls`

type flags struct {
	config      string
	keyFile     string
	tlsDir      string
	namespace   string
	apiAddr     string
	metricsAddr string
	healthAddr  string

	gitCredentialsDir    string
	gitCredentialsSecret string
	gitCacheDir          string
	gitCacheSize         resource.QuantityValue
}

func main() { os.Exit(run(os.Args[1:], os.Stderr)) }

func run(args []string, stderr io.Writer) int {
	f := flags{gitCacheSize: resource.QuantityValue{Quantity: resource.MustParse(defaultGitCacheSize)}}
	fs := flag.NewFlagSet("kaddie-tools", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&f.config, "config", "/etc/kaddie-tools/config.yaml", "path to config.yaml")
	fs.StringVar(&f.keyFile, "redaction-key-file", defaultKeyFile, "file holding the HMAC key for redaction tags")
	fs.StringVar(&f.tlsDir, "tls-dir", defaultTLSDir, "directory holding tls.crt and tls.key")
	fs.StringVar(&f.namespace, "namespace", "kaddie-system", "namespace of the SREProposals the harness reads")
	fs.StringVar(&f.apiAddr, "api-address", ":8443", "address of the HTTPS API")
	fs.StringVar(&f.metricsAddr, "metrics-address", ":9090", "address of /metrics")
	fs.StringVar(&f.healthAddr, "health-address", ":8081", "address of /healthz and /readyz")
	fs.StringVar(&f.gitCredentialsDir, "git-credentials-dir", defaultGitCredentialsDir, "directory holding one git credential per host, in a file named after it")
	fs.StringVar(&f.gitCredentialsSecret, "git-credentials-secret", "kaddie-git-credentials", "name of the Secret mounted at --git-credentials-dir, for messages")
	fs.StringVar(&f.gitCacheDir, "git-cache-dir", defaultGitCacheDir, "directory for fetched git trees")
	fs.Var(&f.gitCacheSize, "git-cache-size", "size limit of the volume --git-cache-dir is on, such as 1Gi")
	showVersion := fs.Bool("version", false, "print the version and exit")
	if err := fs.Parse(args); err != nil {
		return exitBadConfig
	}
	if *showVersion {
		fmt.Println(version.String("kaddie-tools"))
		return exitOK
	}

	if f.gitCacheSize.Sign() <= 0 {
		fmt.Fprintf(stderr, "kaddie-tools: --git-cache-size must be above 0, got %s\n", f.gitCacheSize.String())
		return exitBadConfig
	}
	file, err := config.Load(f.config)
	if err != nil {
		fmt.Fprintln(stderr, "kaddie-tools:", err)
		return exitBadConfig
	}
	key, err := redact.LoadKey(f.keyFile)
	if err != nil {
		fmt.Fprintln(stderr, "kaddie-tools:", err)
		fmt.Fprintln(stderr, keyHelp)
		return exitFailure
	}
	tlsCfg, err := servingcert.TLSConfig(filepath.Join(f.tlsDir, "tls.crt"), filepath.Join(f.tlsDir, "tls.key"))
	if err != nil {
		fmt.Fprintf(stderr, "kaddie-tools: TLS key pair in %s: %v\n", f.tlsDir, err)
		fmt.Fprintln(stderr, tlsHelp)
		return exitFailure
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
	log.Info("kaddie-tools starting", "version", version.String("kaddie-tools"))
	if err := serve(ctx, file, f, key, tlsCfg, log); err != nil {
		log.Error("kaddie-tools stopped", "error", err.Error())
		if errors.As(err, new(*config.Error)) {
			return exitBadConfig
		}
		return exitFailure
	}
	return exitOK
}
