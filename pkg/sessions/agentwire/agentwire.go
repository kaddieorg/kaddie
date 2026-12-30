// Package agentwire is the wire contract of kaddie-sessions' agent operations
// (harness §5.2, Session Store §8.7): HTTP+JSON over TLS. The server in
// pkg/sessions/server and the client in pkg/agent/sessions both use it.
package agentwire

import (
	"encoding/json"

	"github.com/kaddieorg/kaddie/pkg/session"
)

// LeaseTokenHeader carries the run's lease token on every operation but
// ClaimRun.
const LeaseTokenHeader = "Kaddie-Lease-Token" //nolint:gosec // G101: a header name, not a credential.

// Paths. {run} is the run ID.
const (
	PathClaim     = "/v1/agent/claim"
	PathHeartbeat = "/v1/agent/runs/{run}/heartbeat"
	PathRecords   = "/v1/agent/runs/{run}/records"
	PathEnd       = "/v1/agent/runs/{run}/end"
)

const MaxWaitSeconds = 30

type ClaimRequest struct {
	AgentThreadID string `json:"agentThreadId"`
	WaitSeconds   int    `json:"waitSeconds"`
}

// ClaimResponse is a claimed run (200). 204 means nothing became eligible.
type ClaimResponse struct {
	RunID         string           `json:"runId"`
	SessionID     string           `json:"sessionId"`
	Attempt       int              `json:"attempt"`
	LeaseToken    string           `json:"leaseToken"`
	LeaseSeconds  int              `json:"leaseSeconds"`
	SessionSource session.Source   `json:"sessionSource"`
	QueuedBy      session.QueuedBy `json:"queuedBy"`
}

type HeartbeatResponse struct {
	LeaseExpiresAt string `json:"leaseExpiresAt"`
}

// ReadResponse is one ReadRun page: records with seq > fromSeq, as stored.
type ReadResponse struct {
	Records   []json.RawMessage `json:"records"`
	NextSeq   uint64            `json:"nextSeq"`
	More      bool              `json:"more"`
	Integrity session.Integrity `json:"integrity"`
}

// AppendRequest appends records; BatchSeq counts from 1 per attempt.
type AppendRequest struct {
	BatchSeq uint64         `json:"batchSeq"`
	Records  []AppendRecord `json:"records"`
}

type AppendRecord struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

type AppendResponse struct {
	FirstSeq uint64 `json:"firstSeq"`
	LastSeq  uint64 `json:"lastSeq"`
}

// EndRequest ends a run. WaitSeconds asks for a new run of the session that
// long after this one ended.
type EndRequest struct {
	Outcome     session.Outcome `json:"outcome"`
	Reason      string          `json:"reason"`
	Summary     string          `json:"summary"`
	WaitSeconds int             `json:"waitSeconds,omitempty"`
}

// ErrorBody is the Session Store §7.2 error envelope. A retryable error may
// also carry a Retry-After header in seconds.
type ErrorBody struct {
	Error ErrorDetail `json:"error"`
}

type ErrorDetail struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}
