package proposal

import (
	"slices"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
)

// Two protections have an exception (base §6.3), so that the agent can ask for
// something only a protected object can give it, and a human still approves
// it: RBAC excepts a patch of kaddie-agent-read that adds read-only rules
// (readrole.go), and KaddieGroup a patch of SREConfig/default that registers a
// repository (repository.go). Either holds only in a proposal whose every
// request patches that one object, so the exempt patch can't ride along with
// another change (T26).

// exception is what a request may be excepted from, and whether it is.
type exception struct {
	// from is the protection the request's proposal may be excepted from, or
	// empty.
	from Reason
	// holds judges the request itself. It is called only when from matches.
	holds func() bool
}

// exceptedProtection returns the protection that a proposal of reqs may be
// excepted from, or "".
func exceptedProtection(reqs []v1alpha1.APIRequest) Reason {
	return exceptedWhen(func(passes func(target) bool) bool { return everyTarget(reqs, passes) })
}

// exceptedWhen is exceptedProtection for targets that every looks at.
func exceptedWhen(every func(passes func(target) bool) bool) Reason {
	switch {
	case every(targetsAgentReadRole):
		return RBAC
	case every(targetsConfig):
		return KaddieGroup
	}
	return ""
}

// everyTarget reports whether there are requests and each one's target
// passes.
func everyTarget(reqs []v1alpha1.APIRequest, passes func(target) bool) bool {
	return len(reqs) > 0 && !slices.ContainsFunc(reqs, func(r v1alpha1.APIRequest) bool {
		t, err := targetOf(r.RequestFields)
		return err != nil || !passes(t)
	})
}

// staticException judges a request on its patch body.
func staticException(from Reason, req v1alpha1.RequestFields) exception {
	return exception{from: from, holds: func() bool {
		if from == RBAC {
			return patchPassesReadRole(req.PatchType, req.Body)
		}
		_, ok := parseRepositoryPatch(req.PatchType, req.Body)
		return ok
	}}
}

// exactException judges a request on what the executor observed.
func exactException(from Reason, obs Observed) exception {
	return exception{from: from, holds: func() bool {
		if from == RBAC {
			return roleStaysReadOnly(obs.DryRun)
		}
		return onlyRegistersRepository(obs.Live, obs.DryRun)
	}}
}

// applyException returns the finding for a protection whose target rule
// matched, or false when the request is excepted from it.
func applyException(prot Protection, ex exception) (Reason, string, bool) {
	switch {
	case prot.Reason != ex.from:
		return prot.Reason, prot.Explanation, true
	case ex.holds():
		return "", "", false
	case ex.from == RBAC:
		return ReadRoleRule, readRoleExplanation, true
	}
	return prot.Reason, prot.Explanation, true
}
