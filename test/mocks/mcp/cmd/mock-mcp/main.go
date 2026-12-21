// Command mock-mcp serves test/mocks/mcp for the kind e2e tests
// (kaddie-tools tab §17): the mock MCP server and mock HTTP API on -listen,
// the admin API on -admin-listen. It is never shipped.
//
// The starting Config is JSON, from the file -config names or else the
// MOCKMCP_CONFIG environment variable. With -tls-cert and -tls-key the main
// listener serves TLS; -client-ca also makes it require a client certificate
// signed by that CA (mTLS). The admin listener is always plain HTTP.
package main

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"time"

	mock "github.com/kaddieorg/kaddie/test/mocks/mcp"
)

func main() {
	listen := flag.String("listen", ":8080", "MCP and HTTP API listen address")
	adminListen := flag.String("admin-listen", ":8081", "admin API listen address")
	configFile := flag.String("config", "", "JSON Config file; default $MOCKMCP_CONFIG")
	cert := flag.String("tls-cert", "", "TLS certificate of the main listener")
	key := flag.String("tls-key", "", "TLS key of the main listener")
	clientCA := flag.String("client-ca", "", "CA bundle a client certificate must chain to (mTLS)")
	flag.Parse()

	raw := []byte(os.Getenv("MOCKMCP_CONFIG"))
	if *configFile != "" {
		var err error
		if raw, err = os.ReadFile(*configFile); err != nil {
			log.Fatal(err)
		}
	}
	var cfg mock.Config
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			log.Fatalf("config: %v", err)
		}
	}
	srv := mock.New(cfg)

	admin := &http.Server{Addr: *adminListen, Handler: srv.Admin(), ReadHeaderTimeout: 5 * time.Second}
	go func() { log.Fatal(admin.ListenAndServe()) }()

	api := &http.Server{Addr: *listen, Handler: srv.Handler(), ReadHeaderTimeout: 5 * time.Second}
	if *clientCA != "" {
		pem, err := os.ReadFile(*clientCA)
		if err != nil {
			log.Fatal(err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			log.Fatal(errors.New("client-ca holds no PEM certificate"))
		}
		api.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert}
	}
	log.Printf("mock MCP server on %s, admin on %s", *listen, *adminListen)
	if *cert != "" {
		log.Fatal(api.ListenAndServeTLS(*cert, *key))
	}
	log.Fatal(api.ListenAndServe())
}
