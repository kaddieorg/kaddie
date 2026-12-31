package proxy

import (
	"fmt"
	"io"
	"net/http"

	authorizationv1 "k8s.io/api/authorization/v1"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/ui/server"
	"github.com/kaddieorg/kaddie/pkg/ui/upstream"
)

// handleTools passes on what kaddie-tools answers at path to a viewer who may
// read SREConfig/default, which is what the answers describe.
func (p *Proxy) handleTools(path string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		viewer, ok := p.d.Reviewer.Authenticate(w, r)
		if !ok || !p.d.Reviewer.Authorize(w, r, viewer, authorizationv1.ResourceAttributes{
			Verb: "get", Group: v1alpha1.Group, Resource: "sreconfigs", Name: v1alpha1.SREConfigName,
		}) {
			return
		}
		token, err := p.d.ToolsToken.Token()
		if err != nil {
			p.toolsFailed(w, r, err.Error(), "The token kaddie-ui calls kaddie-tools with is unavailable.")
			return
		}
		out, err := http.NewRequestWithContext(r.Context(), http.MethodGet, p.tools.Scheme+"://"+p.tools.Host+path, http.NoBody)
		if err != nil {
			p.toolsFailed(w, r, err.Error(), "The request to kaddie-tools could not be built.")
			return
		}
		out.Header.Set("Accept", "application/json")
		out.Header.Set("Authorization", "Bearer "+token)
		out.Header.Set("User-Agent", "kaddie-ui/"+p.d.Version)
		server.Annotate(r).Upstream = "tools"
		resp, err := p.toolsClient.Do(out)
		if err != nil {
			if clientGone(err) {
				return
			}
			p.toolsFailed(w, r, upstream.FailureCause(err), "kaddie-tools could not be reached.")
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			status := fmt.Sprintf("HTTP %d", resp.StatusCode)
			p.toolsFailed(w, r, status, "kaddie-tools answered with "+status+".")
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = io.Copy(w, resp.Body)
	}
}

func (p *Proxy) toolsFailed(w http.ResponseWriter, r *http.Request, cause, message string) {
	p.d.Log.Warn("kaddie-tools request failed", "reason", server.CodeUpstreamError, "cause", cause)
	server.WriteError(w, r, http.StatusBadGateway, server.CodeUpstreamError, message)
}
