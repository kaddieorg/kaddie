package renderstep

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitadapter/source"
	"github.com/kaddieorg/kaddie/pkg/githost"
	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	"github.com/kaddieorg/kaddie/pkg/gitproposal/gitbase"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	"github.com/kaddieorg/kaddie/pkg/render"
	"github.com/kaddieorg/kaddie/pkg/render/preview"
	"github.com/kaddieorg/kaddie/pkg/render/sandbox"
	"github.com/kaddieorg/kaddie/pkg/version"
)

const (
	// maxInterruptions is how often a render may take the sandbox down before
	// it counts as one that needs too much memory.
	maxInterruptions = 3
	hostTimeout      = 2 * time.Minute
	discoveryTimeout = time.Minute
	// maxVersionChars is the CRD's limit for rendererVersion.
	maxVersionChars = 63
)

// The names below WorkDir are fixed: a tool's error can hold one, and
// status.render must not change with it.
const (
	objectsDir = "objects"
	baseDir    = "base"
	headDir    = "head"
)

// render returns the status to record for p, or an error when there is
// nothing to record.
func (s *Step) render(ctx context.Context, p *v1alpha1.SREProposal, repo v1alpha1.Repository, known *progress) (v1alpha1.RenderStatus, error) {
	if err := s.checkMode(ctx); err != nil {
		return v1alpha1.RenderStatus{}, err
	}
	if err := s.emptyWorkDir(); err != nil {
		return v1alpha1.RenderStatus{}, treeError(err)
	}
	defer func() { _ = s.emptyWorkDir() }()

	now := metav1.Now().Rfc3339Copy()
	status := v1alpha1.RenderStatus{RendererVersion: rendererVersion(version.Version, render.ToolVersions()), RenderedAt: &now}
	edits := p.Spec.Git.Edits
	paths, outside := toRender(repo.DeployPaths, edits)
	finding, err := s.prepare(ctx, p.Spec.Git, repo, &status)
	if err == nil && len(paths) > preview.MaxDeployPaths {
		err = &failedError{preview.ReasonTooLarge}
	}
	var results []rendered
	if err == nil {
		results, err = s.renderDeployPaths(ctx, paths, edits, outside, known)
	}
	var failed *failedError
	if errors.As(err, &failed) {
		return preview.Failed(status, failed.reason, gitproposal.AffectedDeployPaths(repo.DeployPaths, edits)), nil
	}
	if err != nil {
		return v1alpha1.RenderStatus{}, err
	}
	outcomes := make([]preview.Outcome, len(results))
	for i, r := range results {
		outcomes[i] = r.Outcome
	}
	if status, err = preview.Status(status, outcomes, s.Status); err != nil {
		return v1alpha1.RenderStatus{}, &source.Retry{Reason: source.Internal}
	}
	if status.Phase != v1alpha1.RenderPhaseFailed && slices.ContainsFunc(outside, func(e v1alpha1.GitEdit) bool { return !consumed(e, results) }) {
		status.Phase, status.Reason = v1alpha1.RenderPhaseUnrenderable, string(gitproposal.UnconsumedPath)
	}
	if status.Reason == "" {
		status.Reason = finding
	}
	return status, nil
}

// toRender returns the deploy paths to render for edits, in the order they are
// registered, and the edits whose file lies outside all of them. Any path whose
// tool can read such a file is rendered to find out whether it does.
func toRender(registered []v1alpha1.DeployPath, edits []v1alpha1.GitEdit) (paths []v1alpha1.DeployPath, outside []v1alpha1.GitEdit) {
	for _, f := range gitproposal.EvaluateDeployPaths(registered, edits) {
		outside = append(outside, edits[f.Edit])
	}
	if len(outside) == 0 {
		return gitproposal.AffectedDeployPaths(registered, edits), nil
	}
	for _, d := range registered {
		if consumesAny(d, edits) || render.ReadsOutside(d) {
			paths = append(paths, d)
		}
	}
	return paths, outside
}

// consumesAny reports whether a file that edits touch lies under the path of d.
func consumesAny(d v1alpha1.DeployPath, edits []v1alpha1.GitEdit) bool {
	return len(gitproposal.AffectedDeployPaths([]v1alpha1.DeployPath{d}, edits)) > 0
}

// rendered is the outcome of one deploy path, with the outside files that its
// render read in each tree.
type rendered struct {
	preview.Outcome
	readBase, readHead []string
}

// consumed reports whether a deploy path that rendered read the file of e in
// the tree where e counts: a deleted file in base, any other in head.
func consumed(e v1alpha1.GitEdit, results []rendered) bool {
	return slices.ContainsFunc(results, func(r rendered) bool {
		read := r.readHead
		if e.Operation == v1alpha1.EditOperationDelete {
			read = r.readBase
		}
		return r.Err == nil && slices.Contains(read, e.Path)
	})
}

// rendererVersion cuts the component's version, not the tools', to the length
// the CRD allows.
func rendererVersion(component, tools string) string {
	tools = " (" + tools + ")"
	component = strings.TrimPrefix(component, "v")
	return component[:min(len(component), max(0, maxVersionChars-len(tools)))] + tools
}

func (s *Step) emptyWorkDir() error {
	return errors.Join(os.RemoveAll(s.WorkDir), os.MkdirAll(s.WorkDir, 0o755)) //nolint:gosec // G301: the sandbox reads it.
}

// prepare checks the proposal against its repository, writes the trees before
// and after the edits below WorkDir, and sets status.HeadTreeSHA. finding is
// the first risk finding of items 2 and 6, which stops nothing.
func (s *Step) prepare(ctx context.Context, g *v1alpha1.GitProposal, repo v1alpha1.Repository, status *v1alpha1.RenderStatus) (finding string, err error) {
	if broken := gitproposal.Validate(g, []v1alpha1.Repository{repo}); len(broken) > 0 {
		return "", &failedError{string(broken[0].Reason)}
	}
	tree, err := s.fetch(ctx, repo, g.BaseSHA)
	if err != nil {
		return "", err
	}
	changes, err := gitproposal.Apply(g.Edits, gitbase.Of(tree))
	if err != nil {
		return "", treeError(err)
	}
	head, _, err := gitbase.HeadTree(tree, changes)
	if err != nil {
		return "", treeError(err)
	}
	status.HeadTreeSHA = head.String()
	for _, name := range []string{baseDir, headDir} {
		if err := tree.Checkout(s.path(name), s.RepoBytes, s.RepoFiles); err != nil {
			return "", treeError(err)
		}
	}
	if err := writeChanges(s.path(headDir), changes); err != nil {
		return "", treeError(err)
	}
	for _, f := range gitproposal.EvaluateChanges(g.Edits, changes) {
		if slices.Contains([]gitproposal.Reason{gitproposal.NonCanonicalPath, gitproposal.DuplicatePath, gitproposal.NonRegularFile}, f.Reason) {
			return string(f.Reason), nil
		}
	}
	return "", nil
}

func (s *Step) path(name string) string { return filepath.Join(s.WorkDir, name) }

// fetch returns the tree of the base commit, after checking its age (GitOps
// §7.1.2 item 5).
func (s *Step) fetch(ctx context.Context, repo v1alpha1.Repository, baseSHA string) (*gitrepo.Tree, error) {
	ctx, cancel := context.WithTimeout(ctx, hostTimeout)
	defer cancel()
	host, err := s.Hosts.Open(ctx, repo)
	if err != nil {
		return nil, err
	}
	tip, err := host.Tip(ctx, repo.TargetBranch)
	if err != nil {
		return nil, treeError(source.HostError(err))
	}
	tree, err := source.FetchBase(ctx, host, tip, baseSHA, s.path(objectsDir), s.RepoBytes)
	if err == nil {
		return tree, nil
	}
	// A host without the API of its kind still serves git, and answers only the
	// question about the commit's age with an error.
	var retry *source.Retry
	if errors.As(err, &retry) && retry.Reason == source.GitHost && errors.Is(host.Recognize(ctx), githost.ErrOtherHost) {
		return nil, &source.Retry{Reason: source.HostNotSupported, Detail: githost.ErrOtherHost.Error()}
	}
	return nil, treeError(err)
}

// writeChanges applies changes to a checkout of the tree they were made from.
func writeChanges(dir string, changes []gitproposal.Change) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	// First, because a new file's directory can take the place of an old file.
	for _, c := range changes {
		if c.Operation == v1alpha1.EditOperationDelete {
			if err := remove(root, filepath.FromSlash(c.Path)); err != nil {
				return err
			}
		}
	}
	for _, c := range changes {
		if c.Operation == v1alpha1.EditOperationDelete {
			continue
		}
		name := filepath.FromSlash(c.Path)
		if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return err
		}
		// An existing file keeps its mode.
		if err := root.WriteFile(name, []byte(c.After), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// remove deletes a file and the directories it leaves empty, which git
// doesn't have.
func remove(root *os.Root, name string) error {
	if err := root.Remove(name); err != nil {
		return err
	}
	for dir := filepath.Dir(name); dir != "."; dir = filepath.Dir(dir) {
		d, err := root.Open(dir)
		if err != nil {
			return err
		}
		left, err := d.ReadDir(-1)
		if err = errors.Join(err, d.Close()); err != nil {
			return err
		}
		if len(left) > 0 {
			return nil
		}
		if err := root.Remove(dir); err != nil {
			return err
		}
	}
	return nil
}

// clusterReading is one reading of API discovery.
type clusterReading struct {
	preview.Cluster
	// unread are the group versions that couldn't be read.
	unread map[schema.GroupVersion]error
}

func (s *Step) readCluster(ctx context.Context) (clusterReading, error) {
	ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	unavailable := func(err error) (clusterReading, error) {
		return clusterReading{}, &source.Retry{Reason: reasonDiscovery, Detail: source.Cause(err)}
	}
	server, err := s.Discovery.ServerVersionWithContext(ctx)
	if err != nil {
		return unavailable(err)
	}
	groups, resources, err := s.Discovery.ServerGroupsAndResourcesWithContext(ctx)
	// One broken aggregated API is common and lasts.
	var partial *discovery.ErrGroupDiscoveryFailed
	if err != nil && !errors.As(err, &partial) {
		return unavailable(err)
	}
	reading := clusterReading{Cluster: preview.NewCluster(server.GitVersion, groups, resources)}
	if partial != nil {
		reading.unread = partial.Groups
	}
	return reading, nil
}

// renderDeployPaths renders each of paths in both trees, and returns those that
// edits affect: a path with an edited file under it, one whose render read a
// file of outside, and one that could not be rendered, since what it reads is
// then unknown. It stops at the first that goes over a limit, which fails the
// whole render.
func (s *Step) renderDeployPaths(ctx context.Context, paths []v1alpha1.DeployPath, edits, outside []v1alpha1.GitEdit, known *progress) ([]rendered, error) {
	cluster, err := s.readCluster(ctx)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, e := range outside {
		files = append(files, e.Path)
	}
	var results []rendered
	for i, d := range paths {
		if err := s.checkMode(ctx); err != nil {
			return nil, err
		}
		r, affected := s.renderDeployPath(ctx, d, consumesAny(d, edits), files, cluster, known)
		if !affected {
			continue
		}
		var retry *source.Retry
		if errors.As(r.Err, &retry) {
			return nil, retry
		}
		results = append(results, r)
		var limit *render.LimitError
		if errors.As(r.Err, &limit) {
			s.Metrics.limits.WithLabelValues(string(limit.Limit)).Inc()
			for _, rest := range gitproposal.AffectedDeployPaths(paths[i+1:], edits) {
				results = append(results, rendered{Outcome: preview.Outcome{DeployPath: rest}})
			}
			break
		}
	}
	return results, nil
}

// renderDeployPath renders d in both trees. holdsEdit says that an edited file
// lies under its path. Without one, d is affected only if it read one of files
// or failed. Otherwise it is left out before the diff, in which a chart with
// random values would show changes of its own.
func (s *Step) renderDeployPath(ctx context.Context, d v1alpha1.DeployPath, holdsEdit bool, files []string, cluster clusterReading, known *progress) (r rendered, affected bool) {
	r.DeployPath = d
	base, err := s.renderTree(ctx, baseDir, d, files, cluster, known)
	if err != nil {
		r.Err = err
		return r, true
	}
	head, err := s.renderTree(ctx, headDir, d, files, cluster, known)
	if err != nil {
		r.Err = err
		return r, true
	}
	r.readBase, r.readHead = base.Read, head.Read
	if !holdsEdit && len(r.readBase) == 0 && len(r.readHead) == 0 {
		return r, false
	}
	r.Requests, r.Err = preview.Diff(d, base.Objects, head.Objects, cluster.Cluster, s.Status)
	if errors.As(r.Err, new(*render.UnrenderableError)) {
		// The error may only mean that the kind's group couldn't be read.
		for _, o := range slices.Concat(base.Objects, head.Objects) {
			if gv := o.GroupVersionKind().GroupVersion(); cluster.unread[gv] != nil {
				r.Err = &source.Retry{Reason: reasonDiscovery, Detail: gv.String()}
				break
			}
		}
	}
	return r, true
}

func (s *Step) renderTree(ctx context.Context, tree string, d v1alpha1.DeployPath, files []string, cluster clusterReading, known *progress) (sandbox.Rendered, error) {
	started := time.Now()
	got, err := s.Sandbox.Render(ctx, sandbox.Request{Tree: s.path(tree), DeployPath: d, Capabilities: cluster.Capabilities(), Limits: s.Limits, Files: files})
	switch {
	case err == nil, errors.As(err, new(*render.UnrenderableError)), errors.As(err, new(*render.LimitError)):
		s.Metrics.duration.WithLabelValues(string(d.Tool)).Observe(time.Since(started).Seconds())
		return got, err
	case !errors.Is(err, sandbox.ErrInterrupted):
		return sandbox.Rendered{}, &source.Retry{Reason: reasonSandbox, Detail: source.Cause(err)}
	}
	if known.interruptions++; known.interruptions < maxInterruptions {
		return sandbox.Rendered{}, &source.Retry{Reason: reasonInterrupted, Detail: fmt.Sprintf("%d of %d", known.interruptions, maxInterruptions)}
	}
	return sandbox.Rendered{}, &render.LimitError{Limit: render.LimitMemory}
}
