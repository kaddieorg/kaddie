package authn

import (
	"context"
	"crypto/sha256"
	"log/slog"
	"sync/atomic"
	"time"

	authzv1 "k8s.io/api/authorization/v1"

	"github.com/kaddieorg/kaddie/pkg/canonicaljson"
)

const (
	// ResourceGroup and ResourceSessions name the virtual resource RBAC
	// evaluates for session operations; no CRD backs it.
	ResourceGroup    = "kaddie.org"
	ResourceSessions = "sresessions"
	ResourceTriggers = "sretriggers"
)

// AccessReviewer makes one SubjectAccessReview and reports whether it allowed
// the request. An error means the review could not be made.
type AccessReviewer interface {
	Review(ctx context.Context, spec authzv1.SubjectAccessReviewSpec) (allowed bool, err error)
}

type AuthorizerConfig struct {
	Reviewer AccessReviewer
	// TTL is caches.accessReviewTTL, capped at MaxAccessReviewTTL.
	TTL     time.Duration
	Now     func() time.Time
	Metrics *Metrics
	Log     *slog.Logger
}

type Authorizer struct {
	cfg   AuthorizerConfig
	now   func() time.Time
	audit audit
	cache ttlCache[bool]
}

func NewAuthorizer(cfg AuthorizerConfig) *Authorizer {
	cfg.Metrics = orMetrics(cfg.Metrics)
	cfg.TTL = min(cfg.TTL, MaxAccessReviewTTL)
	return &Authorizer{cfg: cfg, now: orNow(cfg.Now), audit: newAudit(cfg.Log)}
}

// Allow checks verb (create, get, list or delete) on sresessions for id. A
// denial is ErrForbidden; a review that cannot be made is ErrAuthorizerUnavailable.
func (z *Authorizer) Allow(ctx context.Context, id Identity, verb string) error {
	attrs := authzv1.ResourceAttributes{Group: ResourceGroup, Resource: ResourceSessions, Verb: verb}
	allowed, err := z.review(ctx, id, attrs)
	if err != nil {
		return err
	}
	if !allowed {
		e := reject(ErrForbidden, "sar_denied")
		z.cfg.Metrics.Count(MethodSAR, OutcomeRejected)
		z.audit.denied("sar_denied", e, "actor", "human:"+id.Username, "resource", ResourceSessions, "verb", verb)
		return e
	}
	z.cfg.Metrics.Count(MethodSAR, OutcomeOK)
	return nil
}

// AllowTrigger checks get on the sretriggers object named name for id: the
// second review a trigger instance read needs (Session Store §9.3).
func (z *Authorizer) AllowTrigger(ctx context.Context, id Identity, name string) error {
	attrs := authzv1.ResourceAttributes{Group: ResourceGroup, Resource: ResourceTriggers, Verb: "get", Name: name}
	allowed, err := z.review(ctx, id, attrs)
	if err != nil {
		return err
	}
	if !allowed {
		e := reject(ErrForbidden, "sar_denied")
		z.cfg.Metrics.Count(MethodSAR, OutcomeRejected)
		z.audit.denied("sar_denied", e, "actor", "human:"+id.Username, "resource", ResourceTriggers, "verb", "get")
		return e
	}
	z.cfg.Metrics.Count(MethodSAR, OutcomeOK)
	return nil
}

func (z *Authorizer) review(ctx context.Context, id Identity, attrs authzv1.ResourceAttributes) (bool, error) {
	key, err := cacheKey(id, attrs)
	if err != nil {
		return false, z.unavailable("review_key_failed")
	}
	now := z.now()
	if allowed, ok := z.cache.get(key, now); ok {
		return allowed, nil
	}
	if n, ok := ctx.Value(reviewCountKey{}).(*atomic.Int64); ok {
		n.Add(1)
	}
	extra := make(map[string]authzv1.ExtraValue, len(id.Extra))
	for k, v := range id.Extra {
		extra[k] = authzv1.ExtraValue(v)
	}
	allowed, err := z.cfg.Reviewer.Review(ctx, authzv1.SubjectAccessReviewSpec{
		User:               id.Username,
		UID:                id.UID,
		Groups:             id.Groups,
		Extra:              extra,
		ResourceAttributes: &attrs,
	})
	if err != nil {
		return false, z.unavailable("sar_failed")
	}
	z.cache.put(key, allowed, z.cfg.TTL, now)
	return allowed, nil
}

type reviewCountKey struct{}

// CountReviews returns a context under which every review that misses the
// cache and reaches the AccessReviewer is counted, and a function that reads
// the count. A list walk uses it to bound the reviews one request makes.
func CountReviews(ctx context.Context) (context.Context, func() int) {
	n := new(atomic.Int64)
	return context.WithValue(ctx, reviewCountKey{}, n), func() int { return int(n.Load()) }
}

func (z *Authorizer) unavailable(reason string) error {
	e := reject(ErrAuthorizerUnavailable, reason)
	z.cfg.Metrics.Count(MethodSAR, OutcomeUnavailable)
	z.audit.denied(reason, e)
	return e
}

func cacheKey(id Identity, attrs authzv1.ResourceAttributes) ([32]byte, error) {
	b, err := canonicaljson.Marshal(struct {
		Identity Identity
		Attrs    authzv1.ResourceAttributes
	}{id, attrs})
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(b), nil
}
