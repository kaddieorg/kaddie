package exec

import (
	"encoding/json"
	"net/http"
	"net/url"

	rbacv1 "k8s.io/api/rbac/v1"

	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/ui/server"
)

// The read-scope editor's dry run (ui §6.7): the operator's edited
// kaddie-agent-read is sent as a server-side dry run of an update, as the
// viewer, and the answer is what it would change and whether the role it
// leaves passes the read-role rule (base §5.4.4). The editor applies it
// through the kube proxy, with the same resourceVersion, so a role that
// changed in between is refused there.

const agentReadRolePath = "/apis/rbac.authorization.k8s.io/v1/clusterroles/kaddie-agent-read"

// ScopePreviewRequest is the body of POST /api/scope/preview: the whole
// edited ClusterRole, with the resourceVersion it was edited from.
type ScopePreviewRequest struct {
	Role json.RawMessage `json:"role"`
}

// ScopePreview is its answer. Problems are proposal.ReadRoleProblems of the
// role the dry run returned; any problem makes the edit high risk, and the
// editor asks the operator to confirm the reasons before applying it.
type ScopePreview struct {
	DryRun   DryRun                 `json:"dryRun"`
	Diff     []FieldChange          `json:"diff"`
	Problems []proposal.RoleProblem `json:"problems"`
	HighRisk bool                   `json:"highRisk"`
}

func (e *Engine) scopePreview(w http.ResponseWriter, r *http.Request) {
	s, ok := e.viewerSession(w, r)
	if !ok {
		return
	}
	var req ScopePreviewRequest
	if !readBody(w, r, &req) {
		return
	}
	var role rbacv1.ClusterRole
	if json.Unmarshal(req.Role, &role) != nil || role.APIVersion != rbacv1.SchemeGroupVersion.String() || role.Kind != "ClusterRole" ||
		role.Name != "kaddie-agent-read" || role.ResourceVersion == "" {
		server.WriteError(w, r, http.StatusBadRequest, server.CodeBadRequest,
			"role must be the ClusterRole kaddie-agent-read of rbac.authorization.k8s.io/v1, with the resourceVersion it was edited from")
		return
	}
	ctx := r.Context()
	live, err := s.kube.do(ctx, http.MethodGet, agentReadRolePath, nil, "", nil)
	if err != nil {
		e.fail(w, r, err, server.CodeUpstreamError)
		return
	}
	if !live.ok() {
		code, _, msg := statusFailure(live)
		switch code {
		case http.StatusForbidden:
			server.WriteError(w, r, code, codeForbidden, "you are not allowed to read kaddie-agent-read: "+cleanMessage(msg))
		case http.StatusNotFound:
			server.WriteError(w, r, code, server.CodeNotFound, "the ClusterRole kaddie-agent-read does not exist")
		default:
			server.WriteError(w, r, http.StatusBadGateway, server.CodeUpstreamError, "reading kaddie-agent-read: "+cleanMessage(msg))
		}
		return
	}
	dry, err := s.kube.do(ctx, http.MethodPut, agentReadRolePath, url.Values{"dryRun": {"All"}}, "application/json", req.Role)
	if err != nil {
		e.fail(w, r, err, server.CodeUpstreamError)
		return
	}
	out := ScopePreview{Diff: []FieldChange{}, Problems: []proposal.RoleProblem{}}
	if !dry.ok() {
		code, reason, msg := statusFailure(dry)
		out.DryRun = DryRun{Status: code, Reason: reason, Message: cleanMessage(msg), Forbidden: code == http.StatusForbidden}
		server.WriteJSON(w, out)
		return
	}
	out.DryRun = DryRun{OK: true, Status: dry.status}
	diff, err := diffBetween(live.body, dry.body, nil, "")
	if err != nil {
		e.fail(w, r, err, server.CodeUpstreamError)
		return
	}
	if diff != nil {
		out.Diff = diff
	}
	if p := proposal.ReadRoleProblems(dry.body); p != nil {
		out.Problems = p
	}
	out.HighRisk = len(out.Problems) > 0
	server.WriteJSON(w, out)
}

// withoutManagedFields drops metadata.managedFields from an object, which is
// bookkeeping a reviewer doesn't need. An object it can't decode is returned
// unchanged.
func withoutManagedFields(obj []byte) json.RawMessage {
	var m map[string]any
	if json.Unmarshal(obj, &m) != nil {
		return obj
	}
	if md, ok := m["metadata"].(map[string]any); ok {
		delete(md, "managedFields")
	}
	b, err := json.Marshal(m)
	if err != nil {
		return obj
	}
	return b
}
