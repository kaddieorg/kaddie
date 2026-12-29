package exec

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/ui/upstream"
)

const (
	callTimeout     = 30 * time.Second
	maxResponseSize = 16 << 20
	proposalNS      = "kaddie-system"
)

var (
	errUnauthenticated = errors.New("the kube-apiserver does not accept the token")
	errUnavailable     = errors.New("the kube-apiserver could not be reached")
)

// kube makes calls to the kube-apiserver as the viewer. The bearer token and
// User-Agent are applied by client-go's wrappers around transport.
type kube struct {
	host string
	hc   *http.Client
	cfg  *rest.Config
	// onMode sees the mode of every SREConfig read; nil records nothing.
	onMode func(v1alpha1.Mode)
}

func newKube(host string, transport http.RoundTripper, token, userAgent string) (*kube, error) {
	if !strings.Contains(host, "://") {
		host = "https://" + host
	}
	cfg := &rest.Config{Host: host, BearerToken: token, UserAgent: userAgent, Transport: transport, Timeout: callTimeout}
	hc, err := rest.HTTPClientFor(cfg)
	if err != nil {
		return nil, err
	}
	return &kube{host: strings.TrimRight(host, "/"), hc: hc, cfg: cfg}, nil
}

type response struct {
	status int
	body   []byte
}

func (r response) ok() bool { return r.status >= 200 && r.status < 300 }

func (k *kube) do(ctx context.Context, method, path string, query url.Values, contentType string, body []byte) (response, error) {
	u := k.host + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd) //nolint:gosec // G704: the host is the operator's kube-apiserver; the path is built from segments unsendable validated.
	if err != nil {
		return response{}, err
	}
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := k.hc.Do(req) //nolint:gosec // G704: see above.
	if err != nil {
		if ctx.Err() != nil {
			return response{}, ctx.Err()
		}
		return response{}, fmt.Errorf("%w: %s", errUnavailable, upstream.FailureCause(err))
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize))
	if err != nil {
		return response{}, fmt.Errorf("%w: reading the answer: %w", errUnavailable, err)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return response{}, errUnauthenticated
	}
	return response{status: resp.StatusCode, body: b}, nil
}

func statusFailure(r response) (code int, reason, message string) {
	code = r.status
	var st metav1.Status
	if json.Unmarshal(r.body, &st) == nil && st.Kind == "Status" {
		if st.Code != 0 {
			code = int(st.Code)
		}
		return code, string(st.Reason), st.Message
	}
	return code, "", http.StatusText(r.status)
}

func proposalPath(name string) string {
	return "/apis/" + v1alpha1.Group + "/v1alpha1/namespaces/" + proposalNS + "/sreproposals/" + url.PathEscape(name)
}

var errNotFound = errors.New("not found")

var errForbidden = errors.New("forbidden")

var errConflict = errors.New("the proposal kept changing")

var errBadPage = errors.New("the page request was refused")

func (k *kube) listProposals(ctx context.Context, limit int, cont string) (*v1alpha1.SREProposalList, error) {
	q := url.Values{"limit": {strconv.Itoa(limit)}}
	if cont != "" {
		q.Set("continue", cont)
	}
	path := "/apis/" + v1alpha1.Group + "/v1alpha1/namespaces/" + proposalNS + "/sreproposals"
	r, err := k.do(ctx, http.MethodGet, path, q, "", nil)
	if err != nil {
		return nil, err
	}
	switch {
	case r.status == http.StatusForbidden:
		return nil, errForbidden
	case r.status == http.StatusBadRequest || r.status == http.StatusGone:
		return nil, errBadPage
	case !r.ok():
		return nil, fmt.Errorf("%w: listing proposals: status %d", errUnavailable, r.status)
	}
	l := &v1alpha1.SREProposalList{}
	if err := json.Unmarshal(r.body, l); err != nil {
		return nil, fmt.Errorf("%w: listing proposals: %w", errUnavailable, err)
	}
	return l, nil
}

func (k *kube) getProposal(ctx context.Context, name string) (*v1alpha1.SREProposal, error) {
	r, err := k.do(ctx, http.MethodGet, proposalPath(name), nil, "", nil)
	if err != nil {
		return nil, err
	}
	switch {
	case r.status == http.StatusNotFound:
		return nil, errNotFound
	case r.status == http.StatusForbidden:
		return nil, errForbidden
	case !r.ok():
		return nil, fmt.Errorf("%w: reading the proposal: status %d", errUnavailable, r.status)
	}
	p := &v1alpha1.SREProposal{}
	if err := json.Unmarshal(r.body, p); err != nil {
		return nil, fmt.Errorf("%w: reading the proposal: %w", errUnavailable, err)
	}
	return p, nil
}

func haltedConfig() *v1alpha1.SREConfig {
	return &v1alpha1.SREConfig{Spec: v1alpha1.SREConfigSpec{Mode: v1alpha1.ModeHalted}}
}

func (k *kube) getConfig(ctx context.Context) (*v1alpha1.SREConfig, error) {
	cfg, err := k.readConfig(ctx)
	if err == nil && k.onMode != nil {
		k.onMode(cfg.Spec.Mode)
	}
	return cfg, err
}

const configPath = "/apis/" + v1alpha1.Group + "/v1alpha1/sreconfigs/" + v1alpha1.SREConfigName

func (k *kube) readConfig(ctx context.Context) (*v1alpha1.SREConfig, error) {
	r, err := k.do(ctx, http.MethodGet, configPath, nil, "", nil)
	if err != nil {
		return nil, err
	}
	if !r.ok() {
		return haltedConfig(), nil
	}
	cfg := &v1alpha1.SREConfig{}
	if json.Unmarshal(r.body, cfg) != nil {
		return haltedConfig(), nil
	}
	return cfg, nil
}

func (k *kube) getRegistrations(ctx context.Context) (registrations, error) {
	r, err := k.do(ctx, http.MethodGet, configPath, nil, "", nil)
	if err != nil || r.status == http.StatusNotFound {
		return registrations{}, err
	}
	cfg := &v1alpha1.SREConfig{}
	if !r.ok() || json.Unmarshal(r.body, cfg) != nil {
		return registrations{unreadable: true}, nil
	}
	return registrations{repositories: cfg.Spec.Repositories}, nil
}

func (k *kube) whoami(ctx context.Context) (string, error) {
	body := []byte(`{"apiVersion":"authentication.k8s.io/v1","kind":"SelfSubjectReview"}`)
	r, err := k.do(ctx, http.MethodPost, "/apis/authentication.k8s.io/v1/selfsubjectreviews", nil, "application/json", body)
	if err != nil {
		return "", err
	}
	if !r.ok() {
		return "", fmt.Errorf("%w: SelfSubjectReview: status %d", errUnavailable, r.status)
	}
	var review struct {
		Status struct {
			UserInfo struct {
				Username string `json:"username"`
			} `json:"userInfo"`
		} `json:"status"`
	}
	if err := json.Unmarshal(r.body, &review); err != nil || review.Status.UserInfo.Username == "" {
		return "", fmt.Errorf("%w: SelfSubjectReview named no user", errUnavailable)
	}
	return review.Status.UserInfo.Username, nil
}

// mayUpdateStatus reports whether the viewer may write the status of the
// proposal, which is what recording a decision on it takes (GitOps §6.4).
func (k *kube) mayUpdateStatus(ctx context.Context, name string) (bool, error) {
	body, err := json.Marshal(authorizationv1.SelfSubjectAccessReview{
		TypeMeta: metav1.TypeMeta{APIVersion: authorizationv1.SchemeGroupVersion.String(), Kind: "SelfSubjectAccessReview"},
		Spec: authorizationv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authorizationv1.ResourceAttributes{
			Verb: "update", Group: v1alpha1.Group, Resource: "sreproposals", Subresource: "status", Namespace: proposalNS, Name: name}},
	})
	if err != nil {
		return false, err
	}
	r, err := k.do(ctx, http.MethodPost, "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews", nil, "application/json", body)
	if err != nil {
		return false, err
	}
	var review authorizationv1.SelfSubjectAccessReview
	if !r.ok() || json.Unmarshal(r.body, &review) != nil {
		return false, fmt.Errorf("%w: SelfSubjectAccessReview: status %d", errUnavailable, r.status)
	}
	return review.Status.Allowed, nil
}

// recordApproval writes a decision on p as it was read: errConflict means that
// p changed since, and nothing is written.
func (k *kube) recordApproval(ctx context.Context, p *v1alpha1.SREProposal, approval v1alpha1.ApprovalStatus) error {
	decided := p.DeepCopy()
	decided.Status.Approval = &approval
	body, err := json.Marshal(decided)
	if err != nil {
		return err
	}
	r, err := k.do(ctx, http.MethodPut, proposalPath(p.Name)+"/status", nil, "application/json", body)
	switch {
	case err != nil:
		return err
	case r.status == http.StatusConflict:
		return errConflict
	case !r.ok():
		_, reason, msg := statusFailure(r)
		return fmt.Errorf("status.approval was not recorded: status %d %s: %s", r.status, reason, truncate(msg, 300))
	}
	return nil
}

func (k *kube) recordExecution(ctx context.Context, p *v1alpha1.SREProposal, exec v1alpha1.ExecutionStatus) error {
	uid := p.UID
	cur := p.DeepCopy()
	for attempt := 0; attempt < 3; attempt++ {
		cur.Status.Execution = &exec
		body, err := json.Marshal(cur)
		if err != nil {
			return err
		}
		r, err := k.do(ctx, http.MethodPut, proposalPath(p.Name)+"/status", nil, "application/json", body)
		if err != nil {
			return err
		}
		if r.ok() {
			return nil
		}
		if r.status != http.StatusConflict {
			_, reason, msg := statusFailure(r)
			return fmt.Errorf("status %d %s: %s", r.status, reason, truncate(msg, 300))
		}
		latest, err := k.getProposal(ctx, p.Name)
		if err != nil {
			return fmt.Errorf("after a conflict: %w", err)
		}
		if latest.UID != uid {
			return errors.New("the proposal was replaced while it ran")
		}
		if latest.Status.Execution != nil && latest.Status.Execution.Phase != "" {
			return errors.New("the proposal already has an outcome, which is never rewritten")
		}
		if latest.Applied() != p.Applied() {
			return errors.New("another operator applied requests of the proposal")
		}
		cur = latest
	}
	return errors.New("the proposal kept changing")
}
