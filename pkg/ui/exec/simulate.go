package exec

import (
	"net/http"

	"github.com/kaddieorg/kaddie/pkg/ui/server"
)

// builtins answers GET /api/policy/builtins.
func (e *Engine) builtins(w http.ResponseWriter, r *http.Request) {
	server.WriteError(w, r, http.StatusNotImplemented, "NotImplemented", "not implemented")
}

// simulate answers POST /api/policy/simulate.
func (e *Engine) simulate(w http.ResponseWriter, r *http.Request) {
	server.WriteError(w, r, http.StatusNotImplemented, "NotImplemented", "not implemented")
}
