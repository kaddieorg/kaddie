package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/kaddieorg/kaddie/pkg/authn"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/session/queue"
	"github.com/kaddieorg/kaddie/pkg/sessions/agentwire"
)

const (
	maxAppendBody = 2 << 20
	// readPageBytes is ReadRun's page size (harness §5.2).
	readPageBytes  = 1 << 20
	maxThreadIDLen = 128
	maxTokenLen    = 256
)

func init() { registerRoutes((*Server).agentRoutes) }

func (s *Server) agentRoutes() []Route {
	return []Route{
		{Method: "POST", Path: agentwire.PathClaim, Op: "ClaimRun", Class: authn.RouteAgent, Write: true, Guarded: true, Handle: s.claimRun},
		{Method: "POST", Path: agentwire.PathHeartbeat, Op: "Heartbeat", Class: authn.RouteAgent, Write: true, Handle: s.heartbeat},
		{Method: "GET", Path: agentwire.PathRecords, Op: "ReadRun", Class: authn.RouteAgent, Handle: s.readRun},
		{Method: "POST", Path: agentwire.PathRecords, Op: "Append", Class: authn.RouteAgent, Write: true, MaxBody: maxAppendBody, Handle: s.appendRecords},
		{Method: "POST", Path: agentwire.PathEnd, Op: "EndRun", Class: authn.RouteAgent, Write: true, Handle: s.endRun},
	}
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errInvalidArgument, fmt.Sprintf(format, args...))
}

func leaseToken(r *http.Request) (string, error) {
	v := r.Header.Values(agentwire.LeaseTokenHeader)
	if len(v) != 1 || v[0] == "" || len(v[0]) > maxTokenLen {
		return "", invalid("exactly one %s header is required", agentwire.LeaseTokenHeader)
	}
	return v[0], nil
}

func held(r *http.Request) (runID, token string, err error) {
	token, err = leaseToken(r)
	return r.PathValue("run"), token, err
}

func (s *Server) claimRun(w http.ResponseWriter, r *http.Request, _ authn.Principal) error {
	var req agentwire.ClaimRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	if req.AgentThreadID == "" || len(req.AgentThreadID) > maxThreadIDLen {
		return invalid("agentThreadId is required and at most %d bytes", maxThreadIDLen)
	}
	if req.WaitSeconds < 0 || req.WaitSeconds > agentwire.MaxWaitSeconds {
		return invalid("waitSeconds must be 0 to %d", agentwire.MaxWaitSeconds)
	}

	ctx, stop := s.Life.DrainContext(r.Context())
	defer stop()
	c, err := s.Sched.Claim(ctx, req.AgentThreadID, time.Duration(req.WaitSeconds)*time.Second)
	switch {
	case err != nil && s.Life.Draining() && errors.Is(err, context.Canceled) && r.Context().Err() == nil:
		w.WriteHeader(http.StatusNoContent)
		return nil
	case err != nil:
		return err
	case c == nil:
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	s.audit("run.claimed", "runId", c.RunID, "sessionId", c.SessionID, "attempt", c.Attempt, "actor", authn.AgentUsername)
	writeJSON(w, http.StatusOK, agentwire.ClaimResponse{
		RunID: c.RunID, SessionID: c.SessionID, Attempt: c.Attempt, LeaseToken: c.LeaseToken,
		LeaseSeconds: c.LeaseSeconds, SessionSource: c.SessionSource, QueuedBy: c.QueuedBy,
	})
	return nil
}

func (s *Server) heartbeat(w http.ResponseWriter, r *http.Request, _ authn.Principal) error {
	runID, token, err := held(r)
	if err != nil {
		return err
	}
	expiry, err := s.Sched.Heartbeat(r.Context(), runID, token)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, agentwire.HeartbeatResponse{LeaseExpiresAt: expiry.UTC().Format(time.RFC3339Nano)})
	return nil
}

func (s *Server) readRun(w http.ResponseWriter, r *http.Request, _ authn.Principal) error {
	runID, token, err := held(r)
	if err != nil {
		return err
	}
	var fromSeq uint64
	if v := r.URL.Query().Get("fromSeq"); v != "" {
		if fromSeq, err = strconv.ParseUint(v, 10, 64); err != nil {
			return invalid("fromSeq must be a non-negative integer")
		}
	}
	sid, err := s.Sched.Held(runID, token)
	if err != nil {
		return err
	}
	page, err := s.Journal.Read(r.Context(), sid, fromSeq+1, 0, 0, readPageBytes)
	if err != nil {
		return err
	}
	if _, err := s.Sched.Held(runID, token); err != nil {
		return err
	}
	resp := agentwire.ReadResponse{Records: make([]json.RawMessage, len(page.Lines)), NextSeq: page.NextSeq - 1, More: page.More, Integrity: page.Integrity}
	for i, l := range page.Lines {
		resp.Records[i] = l
	}
	writeJSON(w, http.StatusOK, resp)
	return nil
}

func (s *Server) appendRecords(w http.ResponseWriter, r *http.Request, _ authn.Principal) error {
	runID, token, err := held(r)
	if err != nil {
		return err
	}
	var req agentwire.AppendRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	drafts := make([]session.Draft, len(req.Records))
	for i, rec := range req.Records {
		drafts[i] = session.Draft{Type: rec.Type, Data: rec.Data}
	}
	res, err := s.Sched.Append(r.Context(), runID, token, req.BatchSeq, drafts)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, agentwire.AppendResponse{FirstSeq: res.FirstSeq, LastSeq: res.LastSeq})
	return nil
}

func (s *Server) endRun(w http.ResponseWriter, r *http.Request, _ authn.Principal) error {
	runID, token, err := held(r)
	if err != nil {
		return err
	}
	var req agentwire.EndRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	sid, _ := s.Sched.Held(runID, token)
	if err := s.Sched.EndRun(r.Context(), runID, token, queue.End{Outcome: req.Outcome, Reason: req.Reason, Summary: req.Summary, WaitSeconds: req.WaitSeconds}); err != nil {
		return err
	}
	s.audit("run.ended", "runId", runID, "sessionId", sid, "outcome", string(req.Outcome), "reason", req.Reason, "actor", authn.AgentUsername)
	writeJSON(w, http.StatusOK, struct{}{})
	return nil
}
