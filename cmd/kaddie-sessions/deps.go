package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"path/filepath"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/authn"
	"github.com/kaddieorg/kaddie/pkg/servingcert"
	"github.com/kaddieorg/kaddie/pkg/sessions/server"
	"github.com/kaddieorg/kaddie/pkg/sessionstore/grpcstore"
)

func buildDeps(ctx context.Context, st *settings, log *slog.Logger) (server.Deps, func(), error) {
	restCfg, err := rest.InClusterConfig()
	if err != nil {
		return server.Deps{}, nil, fmt.Errorf("in-cluster kube config: %w", err)
	}
	kube, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return server.Deps{}, nil, fmt.Errorf("kube client: %w", err)
	}
	dyn, err := dynamic.NewForConfig(restCfg)
	if err != nil {
		return server.Deps{}, nil, fmt.Errorf("dynamic client: %w", err)
	}
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		return server.Deps{}, nil, err
	}
	control, err := client.NewWithWatch(restCfg, client.Options{Scheme: scheme})
	if err != nil {
		return server.Deps{}, nil, fmt.Errorf("SREConfig client: %w", err)
	}

	tlsCfg, err := servingcert.TLSConfig(filepath.Join(tlsDir, "tls.crt"), filepath.Join(tlsDir, "tls.key"))
	if err != nil {
		return server.Deps{}, nil, fmt.Errorf("TLS key pair in %s: %w", tlsDir, err)
	}
	dialCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	store, err := grpcstore.Dial(dialCtx, st.StoreSocket)
	if err != nil {
		return server.Deps{}, nil, fmt.Errorf("store driver on %s: %w", st.StoreSocket, err)
	}
	apiL, err := listen(st.APIPort)
	if err != nil {
		_ = store.Close()
		return server.Deps{}, nil, err
	}
	probeL, err := listen(probePort)
	if err != nil {
		_ = store.Close()
		_ = apiL.Close()
		return server.Deps{}, nil, err
	}

	var hooksL net.Listener
	if st.Triggers.WebhooksEnabled {
		if hooksL, err = listen(st.WebhookPort); err != nil {
			_ = store.Close()
			_ = apiL.Close()
			_ = probeL.Close()
			return server.Deps{}, nil, err
		}
	}

	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return server.Deps{
		Store: store, Kube: kube, Control: control, Dynamic: dyn,
		TokenReviewer: authn.NewKubeTokenReviewer(kube), AccessReviewer: authn.NewKubeAccessReviewer(kube),
		Registry: reg,
		API:      apiL, TLS: tlsCfg, Webhooks: hooksL,
		Probe: probeL, Log: log,
	}, func() { _ = store.Close() }, nil
}
