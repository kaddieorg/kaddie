package server

import (
	"encoding/json"
	"net/http"
)

// Stable codes of the error envelope (design "HTTP routes"). They double as
// the reason strings in logs and metric labels.
const (
	CodeUnauthenticated    = "Unauthenticated"
	CodeNotAllowed         = "NotAllowed"
	CodeForbidden          = "Forbidden"
	CodeAssertionRejected  = "AssertionRejected"
	CodeSignInUnavailable  = "SignInUnavailable"
	CodeNotFound           = "NotFound"
	CodeBadRequest         = "BadRequest"
	CodeUpstreamError      = "UpstreamError"
	CodePreviewUnavailable = "PreviewUnavailable"
)

type envelope struct {
	Error envelopeBody `json:"error"`
}

type envelopeBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// WriteError answers an /api request kaddie-ui itself refuses or fails with
// the JSON envelope {"error":{"code","message"}}. message is plain text and
// must never hold a token, a request body or record content. The code also
// becomes the request's reason in the log and the outcome label of
// kaddie_ui_requests_total.
func WriteError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	Annotate(r).Reason = code
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(envelope{Error: envelopeBody{Code: code, Message: message}})
}

// WriteJSON answers 200 with v as JSON.
func WriteJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

func notFoundAPI(w http.ResponseWriter, r *http.Request) {
	WriteError(w, r, http.StatusNotFound, CodeNotFound, "no such API route")
}
