//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/test/detections"
	"github.com/kaddieorg/kaddie/test/internal/testutil"
)

// auditEvent holds the audit.k8s.io/v1 Event fields the tests read.
type auditEvent struct {
	AuditID string `json:"auditID"`
	Stage   string `json:"stage"`
	Verb    string `json:"verb"`
	// RequestReceived is stamped by the API server's clock.
	RequestReceived time.Time `json:"requestReceivedTimestamp"`
	User            struct {
		Username string              `json:"username"`
		UID      string              `json:"uid"`
		Groups   []string            `json:"groups"`
		Extra    map[string][]string `json:"extra"`
	} `json:"user"`
	ImpersonatedUser *struct {
		Username string `json:"username"`
	} `json:"impersonatedUser"`
	ObjectRef *struct {
		Resource    string `json:"resource"`
		Subresource string `json:"subresource"`
		Namespace   string `json:"namespace"`
		Name        string `json:"name"`
		APIGroup    string `json:"apiGroup"`
	} `json:"objectRef"`
	ResponseStatus *struct {
		Code int `json:"code"`
	} `json:"responseStatus"`
	RequestObject json.RawMessage `json:"requestObject"`
	UserAgent     string          `json:"userAgent"`
	RequestURI    string          `json:"requestURI"`

	// line is the event as the log has it.
	line []byte
}

// detections returns the IDs of the audit rules in deploy/detections/sigma
// that the event fires.
func (e auditEvent) detections(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(testutil.Path("deploy", "detections", "sigma", "*.yml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no Sigma rules: %v", err)
	}
	var event map[string]any
	if err := json.Unmarshal(e.line, &event); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, file := range files {
		rule, err := detections.Parse(mustReadFile(t, file))
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		id, _, _ := strings.Cut(rule.Title, " ")
		if rule.LogSource.Product == "kubernetes" && rule.Match(event) && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// auditEvents returns the ResponseComplete events of the cluster's audit
// log that match, polling briefly because the API server writes the log
// asynchronously.
func auditEvents(t *testing.T, match func(auditEvent) bool, want int) []auditEvent {
	t.Helper()
	var found []auditEvent
	deadline := time.Now().Add(20 * time.Second)
	for {
		found = found[:0]
		out, err := runCmd("docker", "exec", cluster+"-control-plane", "cat", "/var/log/kubernetes/audit/audit.log")
		if err != nil {
			t.Fatalf("reading the audit log: %v", err)
		}
		sc := bufio.NewScanner(strings.NewReader(out))
		sc.Buffer(make([]byte, 1<<20), 16<<20)
		for sc.Scan() {
			var e auditEvent
			if json.Unmarshal(sc.Bytes(), &e) != nil || e.Stage != "ResponseComplete" {
				continue
			}
			if match(e) {
				e.line = bytes.Clone(sc.Bytes())
				found = append(found, e)
			}
		}
		if len(found) >= want || time.Now().After(deadline) {
			return found
		}
		time.Sleep(time.Second)
	}
}

// statusWritesTo matches status writes to one proposal.
func statusWritesTo(name string) func(auditEvent) bool {
	return func(e auditEvent) bool {
		return e.ObjectRef != nil && e.ObjectRef.Resource == "sreproposals" && e.ObjectRef.Subresource == "status" &&
			e.ObjectRef.Name == name && (e.Verb == "update" || e.Verb == "patch")
	}
}
