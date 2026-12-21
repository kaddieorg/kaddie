package exec

import (
	"net/http"

	"github.com/kaddieorg/kaddie/pkg/ui/server"
)

// graph answers GET /api/resources/{group}/{version}/{resource}/{namespace}/{name}/graph.
func (e *Engine) graph(w http.ResponseWriter, r *http.Request) {
	server.WriteError(w, r, http.StatusNotImplemented, "NotImplemented", "not implemented")
}
