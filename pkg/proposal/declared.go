package proposal

import (
	"slices"
	"sync"

	"k8s.io/apimachinery/pkg/api/meta"
	runtimeschema "k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	"github.com/kaddieorg/kaddie/pkg/internal/jsondoc"
	"github.com/kaddieorg/kaddie/pkg/proposal/changes"
	"github.com/kaddieorg/kaddie/pkg/proposal/schema"
)

// DeclaredFinding is a finding about an object that a file of a Git proposal
// declares. Its Request is NoRequest.
type DeclaredFinding struct {
	// Edit is the index in spec.git.edits.
	Edit int `json:"edit"`
	// Document is the position in the file after the edit.
	Document int `json:"document"`
	Finding
}

// EvaluateDeclared evaluates the built-in protections on the objects that a
// Git proposal's files declare (GitOps §7.1.2 item 8), as the create or the
// patch of each. A patch changes exactly the fields that differ between the
// two manifests. manifests are those of the whole proposal, because an
// exception holds only when every one of them patches the excepted object;
// it is then judged on the two manifests, as EvaluateExact judges it on the
// live object and the dry run.
//
// An object whose address is invalid is Malformed and nothing else. The
// resource is derived from the kind without discovery, which is right for
// every kind in the catalogue.
func EvaluateDeclared(manifests []gitproposal.ManifestChange, schemas schema.Provider) []DeclaredFinding {
	var out []DeclaredFinding
	add := func(m gitproposal.ManifestChange, findings ...Finding) {
		for _, f := range findings {
			out = append(out, DeclaredFinding{Edit: m.Edit, Document: m.Document, Finding: f})
		}
	}
	reqs := make([]v1alpha1.RequestFields, len(manifests))
	targets := make([]target, len(manifests))
	for i, m := range manifests {
		reqs[i] = declaredRequest(m)
		// As for a create, the target takes its names from the manifest. One
		// that is invalid stays empty, and then nothing is excepted.
		if t, err := targetOf(reqs[i]); err == nil {
			if m.Before != nil {
				t.verb = v1alpha1.RequestVerbPatch
			}
			targets[i] = t
		}
	}
	excepted := exceptedWhen(func(passes func(target) bool) bool {
		return len(targets) > 0 && !slices.ContainsFunc(targets, func(t target) bool { return !passes(t) })
	})
	for i, m := range manifests {
		req, t := reqs[i], targets[i]
		if _, bad := addressOf(req); len(bad) > 0 {
			for _, rule := range bad {
				add(m, malformedFinding(NoRequest, rule))
			}
			continue
		}
		if len(t.namespaces) == 0 && !targetsConfig(t) && !targetsAgentReadRole(t) {
			t.namespaces = m.Namespaces
		}
		add(m, matchProtections(protectionInput{
			index:     NoRequest,
			t:         t,
			exception: exactException(excepted, Observed{Live: m.Before, DryRun: m.After}),
			changed: sync.OnceValue(func() requestChanges {
				root := rootOf(req, t, schemas)
				chs := changes.Static(v1alpha1.RequestVerbCreate, "", m.After, root)
				if m.Before != nil {
					if diff, err := changes.Diff(m.Before, m.After); err == nil {
						chs = diff
					}
				}
				return requestChanges{root: root, own: withoutIgnored(chs, "")}
			}),
		})...)
	}
	return out
}

// declaredRequest is the create of the object a manifest declares.
func declaredRequest(m gitproposal.ManifestChange) v1alpha1.RequestFields {
	doc, _ := jsondoc.Decode(m.After)
	object, _ := doc.(map[string]any)
	metadata, _ := object["metadata"].(map[string]any)
	field := func(of map[string]any, name string) string {
		s, _ := of[name].(string)
		return s
	}
	resource, _ := meta.UnsafeGuessKindToResource(runtimeschema.GroupVersionKind{Kind: field(object, "kind")})
	return v1alpha1.RequestFields{
		Verb:       v1alpha1.RequestVerbCreate,
		APIVersion: field(object, "apiVersion"),
		Resource:   resource.Resource,
		Namespace:  field(metadata, "namespace"),
		Name:       field(metadata, "name"),
		Body:       string(m.After),
	}
}
