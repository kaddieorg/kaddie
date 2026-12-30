package proposal

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"k8s.io/apimachinery/pkg/util/validation"
	kjson "sigs.k8s.io/json"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/internal/jsondoc"
	"github.com/kaddieorg/kaddie/pkg/proposal/changes"
)

// Why BuildRepositoryProposal builds nothing. The error it returns wraps one
// of these and says what to do about it.
var (
	// ErrRegisteredDifferently: the name is registered with another URL, or
	// the URL under another name.
	ErrRegisteredDifferently = errors.New("the repository is registered differently")
	// ErrTargetBranchDiffers: the repository is registered with another target
	// branch, which a repository proposal can't change.
	ErrTargetBranchDiffers = errors.New("the repository is registered with another target branch")
	// ErrAlreadyRegistered: the repository is registered with these very
	// deploy paths.
	ErrAlreadyRegistered = errors.New("the repository is already registered with these deploy paths")
	// ErrMalformedDeployPath: a deploy path breaks a rule of GitOps §5.3.
	ErrMalformedDeployPath = errors.New("malformed deploy path")
)

// RepositoryChange is what a repository proposal asks for. It doesn't hold
// the entry's index, which moves between two proposals for the same change,
// and an empty list is always nil, so reflect.DeepEqual compares two.
type RepositoryChange struct {
	Name string
	// Add is the entry to append, or nil when the proposal replaces the
	// deploy paths of the entry Name.
	Add *v1alpha1.Repository
	// DeployPaths replace the entry's when Add is nil.
	DeployPaths []v1alpha1.DeployPath
}

const appendRepositoryPath = "/spec/repositories/-"

type jsonPatchOp struct {
	Op    string `json:"op"`
	Path  string `json:"path"`
	Value any    `json:"value"`
}

// BuildRepositoryProposal returns the proposal that makes live hold want
// (GitOps §13.5): one JSON Patch of SREConfig/default that appends want or,
// when it is registered, tests its name at its index and replaces its deploy
// paths. The patch can't reach any other field.
func BuildRepositoryProposal(live *v1alpha1.SREConfig, want v1alpha1.Repository, justification string) (v1alpha1.SREProposalSpec, error) {
	for _, d := range want.DeployPaths {
		if problem := deployPathProblem(d); problem != "" {
			return v1alpha1.SREProposalSpec{}, fmt.Errorf("%w %q: %s", ErrMalformedDeployPath, d.Name, problem)
		}
	}
	index, err := registeredAt(live.Spec.Repositories, want)
	if err != nil {
		return v1alpha1.SREProposalSpec{}, err
	}
	ops := []jsonPatchOp{{Op: "add", Path: appendRepositoryPath, Value: want}}
	if index >= 0 {
		entry := "/spec/repositories/" + strconv.Itoa(index)
		ops = []jsonPatchOp{
			{Op: "test", Path: entry + "/name", Value: want.Name},
			{Op: "replace", Path: entry + "/deployPaths", Value: append([]v1alpha1.DeployPath{}, want.DeployPaths...)},
		}
	}
	body, err := json.Marshal(ops)
	if err != nil {
		return v1alpha1.SREProposalSpec{}, err
	}
	return v1alpha1.SREProposalSpec{
		Type: v1alpha1.ProposalTypeAPI,
		API: &v1alpha1.APIProposal{Requests: []v1alpha1.APIRequest{{RequestFields: v1alpha1.RequestFields{
			Verb:       v1alpha1.RequestVerbPatch,
			APIVersion: v1alpha1.GroupVersion.String(),
			Resource:   "sreconfigs",
			Name:       v1alpha1.SREConfigName,
			PatchType:  v1alpha1.PatchTypeJSONPatch,
			Body:       string(body),
		}}}},
		Justification: justification,
	}, nil
}

// registeredAt returns the index of the entry whose deploy paths want
// replaces, or -1 when neither its name nor its URL is registered.
func registeredAt(repos []v1alpha1.Repository, want v1alpha1.Repository) (int, error) {
	index := slices.IndexFunc(repos, func(r v1alpha1.Repository) bool { return r.Name == want.Name })
	if index < 0 {
		index = slices.IndexFunc(repos, func(r v1alpha1.Repository) bool { return r.URL == want.URL })
	}
	if index < 0 {
		return -1, nil
	}
	r := repos[index]
	if r.Name != want.Name || r.URL != want.URL {
		return 0, fmt.Errorf("%w: %q has the URL %s", ErrRegisteredDifferently, r.Name, r.URL)
	}
	if r.TargetBranch != want.TargetBranch {
		return 0, fmt.Errorf("%w: %q has %q. A person changes it in SREConfig", ErrTargetBranchDiffers, r.Name, r.TargetBranch)
	}
	if reflect.DeepEqual(withoutEmptyLists(r.DeployPaths), withoutEmptyLists(want.DeployPaths)) {
		return 0, fmt.Errorf("%w: %q", ErrAlreadyRegistered, r.Name)
	}
	return index, nil
}

const maxExtraArgs = 64

// deployPathProblem says what is wrong with d (GitOps §5.3), or "".
func deployPathProblem(d v1alpha1.DeployPath) string {
	switch {
	case d.Name == "":
		return "it has no name"
	case d.Path == "":
		return `it has no path. The root of the repository is "."`
	case strings.HasPrefix(d.Path, "/") || strings.Contains(d.Path, `\`) || slices.Contains(strings.Split(d.Path, "/"), ".."):
		return `the path must be relative to the root of the repository, with / between segments and no ".."`
	case strings.ContainsFunc(d.Name+d.Path, unicode.IsControl):
		return "the name or the path holds a control character"
	case !slices.Contains([]v1alpha1.RenderTool{"Plain", "Helm", "Kustomize"}, d.Tool):
		return "the tool must be Plain, Helm or Kustomize"
	case d.Namespace != "" && len(validation.IsDNS1123Label(d.Namespace)) > 0:
		return "the namespace is not a DNS label"
	case len(d.ExtraArgs) > maxExtraArgs:
		return fmt.Sprintf("it has more than %d extraArgs", maxExtraArgs)
	}
	return ""
}

// withoutEmptyLists returns paths with nil for each empty list, which means
// the same to the API server.
func withoutEmptyLists(paths []v1alpha1.DeployPath) []v1alpha1.DeployPath {
	if len(paths) == 0 {
		return nil
	}
	paths = slices.Clone(paths)
	for i := range paths {
		if len(paths[i].ExtraArgs) == 0 {
			paths[i].ExtraArgs = nil
		}
	}
	return paths
}

// IsRepositoryProposal reports whether p is a repository proposal: one
// request, which is a patch BuildRepositoryProposal could have written.
func IsRepositoryProposal(p *v1alpha1.SREProposal) bool {
	_, ok := RepositoryOf(p)
	return ok
}

// RepositoryOf returns what p asks for when it is a repository proposal.
func RepositoryOf(p *v1alpha1.SREProposal) (RepositoryChange, bool) {
	if p.Spec.Type != v1alpha1.ProposalTypeAPI || p.Spec.API == nil || len(p.Spec.API.Requests) != 1 ||
		!everyTarget(p.Spec.API.Requests, targetsConfig) {
		return RepositoryChange{}, false
	}
	req := p.Spec.API.Requests[0]
	return parseRepositoryPatch(req.PatchType, req.Body)
}

// TargetsSREConfig reports whether req is about SREConfig/default.
func TargetsSREConfig(req v1alpha1.RequestFields) bool {
	t, err := targetOf(req)
	return err == nil && t.group == v1alpha1.Group && t.resource == "sreconfigs" && slices.Equal(t.names, []string{v1alpha1.SREConfigName})
}

var repositoriesField = []string{"spec", "repositories"}

// TouchesRepositories reports whether req is a patch of SREConfig/default that
// writes spec.repositories, or the whole spec with it.
func TouchesRepositories(req v1alpha1.RequestFields) bool {
	if req.Verb != v1alpha1.RequestVerbPatch || !TargetsSREConfig(req) {
		return false
	}
	if req.PatchType != v1alpha1.PatchTypeJSONPatch {
		var doc map[string]json.RawMessage
		if json.Unmarshal([]byte(req.Body), &doc) != nil {
			return false
		}
		raw, ok := doc["spec"]
		var spec map[string]json.RawMessage
		if json.Unmarshal(raw, &spec) != nil || spec == nil {
			return ok
		}
		_, ok = spec["repositories"]
		return ok
	}
	var ops []struct{ Op, Path, From string }
	if json.Unmarshal([]byte(req.Body), &ops) != nil {
		return false
	}
	for _, op := range ops {
		if op.Op != "test" && overlapsRepositories(op.Path) || op.Op == "move" && overlapsRepositories(op.From) {
			return true
		}
	}
	return false
}

// overlapsRepositories reports whether a JSON Pointer names spec.repositories,
// something in it, or an object that holds it.
func overlapsRepositories(pointer string) bool {
	path := strings.Split(pointer, "/")[1:]
	n := min(len(path), len(repositoriesField))
	return slices.Equal(path[:n], repositoriesField[:n])
}

// targetsConfig reports whether t is a patch of SREConfig/default.
func targetsConfig(t target) bool {
	return t.group == v1alpha1.Group && t.resource == "sreconfigs" && t.subresource == "" &&
		t.verb == v1alpha1.RequestVerbPatch && len(t.namespaces) == 0 &&
		len(t.names) == 1 && t.names[0] == v1alpha1.SREConfigName
}

var deployPathsPath = regexp.MustCompile(`^(/spec/repositories/(?:0|[1-9][0-9]*))/deployPaths$`)

// parseRepositoryPatch reads a patch body of SREConfig/default as one of the
// two patches of GitOps §13.5, with nothing else in it. A merge patch fails
// whatever it holds: it replaces the whole list, so its text doesn't show
// which entries it changes.
func parseRepositoryPatch(pt v1alpha1.PatchType, body string) (RepositoryChange, bool) {
	var ops []struct {
		Op    string          `json:"op"`
		Path  string          `json:"path"`
		Value json.RawMessage `json:"value"`
	}
	if pt != v1alpha1.PatchTypeJSONPatch || !decodeStrict([]byte(body), &ops) {
		return RepositoryChange{}, false
	}
	switch {
	case len(ops) == 1 && ops[0].Op == "add" && ops[0].Path == appendRepositoryPath:
		var r v1alpha1.Repository
		if !decodeStrict(ops[0].Value, &r) || r.Name == "" || r.URL == "" || r.TargetBranch == "" {
			return RepositoryChange{}, false
		}
		r.DeployPaths = withoutEmptyLists(r.DeployPaths)
		return RepositoryChange{Name: r.Name, Add: &r}, true
	case len(ops) == 2 && ops[0].Op == "test" && ops[1].Op == "replace":
		entry := deployPathsPath.FindStringSubmatch(ops[1].Path)
		var name string
		var paths []v1alpha1.DeployPath
		if entry == nil || ops[0].Path != entry[1]+"/name" ||
			!decodeStrict(ops[0].Value, &name) || name == "" ||
			!decodeStrict(ops[1].Value, &paths) || paths == nil {
			return RepositoryChange{}, false
		}
		return RepositoryChange{Name: name, DeployPaths: withoutEmptyLists(paths)}, true
	}
	return RepositoryChange{}, false
}

// decodeStrict decodes b as the API server does, with case-sensitive keys, and
// fails on an unknown or repeated one.
func decodeStrict(b []byte, into any) bool {
	strict, err := kjson.UnmarshalStrict(b, into)
	return err == nil && len(strict) == 0
}

// onlyRegistersRepository judges the repository exception from the live
// SREConfig and the one the dry run returned: they differ at most in one
// entry that was added, or in the deploy paths of one entry. Objects that
// can't be read as an SREConfig fail.
func onlyRegistersRepository(live, dryRun json.RawMessage) bool {
	diff, err := changes.Diff(live, dryRun)
	if err != nil {
		return false
	}
	for _, c := range withoutIgnored(diff, "") {
		if !beneathAny(c.Path, [][]string{{"spec", "repositories"}}) {
			return false
		}
	}
	before, ok1 := repositoriesOf(live)
	after, ok2 := repositoriesOf(dryRun)
	if !ok1 || !ok2 {
		return false
	}
	if len(after) == len(before)+1 {
		for i := range after {
			if reflect.DeepEqual(slices.Delete(slices.Clone(after), i, i+1), before) {
				return true
			}
		}
		return false
	}
	if len(after) != len(before) {
		return false
	}
	changed := 0
	for i := range before {
		if reflect.DeepEqual(before[i], after[i]) {
			continue
		}
		changed++
		delete(before[i], "deployPaths")
		delete(after[i], "deployPaths")
		if !reflect.DeepEqual(before[i], after[i]) {
			return false
		}
	}
	return changed <= 1
}

// repositoriesOf returns the entries of an SREConfig as the server wrote them.
func repositoriesOf(config json.RawMessage) ([]map[string]any, bool) {
	doc, err := jsondoc.Decode(config)
	obj, _ := doc.(map[string]any)
	if err != nil || obj["apiVersion"] != v1alpha1.GroupVersion.String() || obj["kind"] != "SREConfig" {
		return nil, false
	}
	spec, _ := obj["spec"].(map[string]any)
	list, _ := spec["repositories"].([]any)
	out := make([]map[string]any, 0, len(list))
	for _, e := range list {
		entry, ok := e.(map[string]any)
		if !ok {
			return nil, false
		}
		out = append(out, entry)
	}
	return out, true
}
