package renderstep

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/githost"
	"github.com/kaddieorg/kaddie/pkg/githost/gitea"
	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	"github.com/kaddieorg/kaddie/pkg/gitproposal/gitbase"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	"github.com/kaddieorg/kaddie/pkg/render"
	"github.com/kaddieorg/kaddie/pkg/render/preview"
	"github.com/kaddieorg/kaddie/pkg/render/sandbox"
	"github.com/kaddieorg/kaddie/pkg/version"
)

const (
	// maxBaseAge is how many commits the base may be behind the tip (GitOps
	// §7.1.2 item 5).
	maxBaseAge = 500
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
	affected := gitproposal.AffectedDeployPaths(repo.DeployPaths, p.Spec.Git.Edits)
	finding, err := s.prepare(ctx, p.Spec.Git, repo, &status)
	var outcomes []preview.Outcome
	if err == nil {
		outcomes, err = s.renderDeployPaths(ctx, affected, known)
	}
	var failed *failedError
	if errors.As(err, &failed) {
		return preview.Failed(status, failed.reason, affected), nil
	}
	if err != nil {
		return v1alpha1.RenderStatus{}, err
	}
	if status, err = preview.Status(status, outcomes, s.Status); err != nil {
		return v1alpha1.RenderStatus{}, &retryError{reason: reasonInternal}
	}
	if status.Reason == "" {
		status.Reason = finding
	}
	return status, nil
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
	if unconsumed := gitproposal.EvaluateDeployPaths(repo.DeployPaths, g.Edits); len(unconsumed) > 0 {
		return "", &failedError{string(unconsumed[0].Reason)}
	}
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
	host, err := s.host(repo)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, hostTimeout)
	defer cancel()
	tip, err := host.Tip(ctx, repo.TargetBranch)
	if err != nil {
		return nil, hostError(err)
	}
	// go-git reads SHA-1 repositories only, and none of their commits has a
	// longer ID.
	if len(baseSHA) != len(tip.String()) {
		return nil, &failedError{reasonBaseTooOld}
	}
	base := plumbing.NewHash(baseSHA)
	if base != tip {
		commits, ancestor, err := host.Distance(ctx, base, tip)
		if err != nil {
			err = hostError(err)
			var retry *retryError
			if errors.As(err, &retry) && retry.detail == "" {
				retry.detail = "the git host's API didn't say how old the base commit is"
			}
			return nil, err
		}
		if !ancestor || commits > maxBaseAge {
			return nil, &failedError{reasonBaseTooOld}
		}
	}
	if err := host.Fetch(ctx, base, s.path(objectsDir), s.RepoBytes); err != nil {
		return nil, hostError(err)
	}
	tree, err := gitrepo.Open(s.path(objectsDir), base)
	if err != nil {
		return nil, treeError(err)
	}
	return tree, nil
}

// host returns the git host of repo with the credential its Secret holds now.
func (s *Step) host(repo v1alpha1.Repository) (githost.Repository, error) {
	unsupported := &retryError{reason: reasonURLNotSupported}
	u, err := url.Parse(repo.URL)
	if err != nil || u.Hostname() == "" {
		return nil, unsupported
	}
	credential, err := s.Credentials.For(u.Hostname())
	if err != nil {
		return nil, hostError(err)
	}
	origin := strings.ToLower(u.Scheme + "://" + u.Host)
	c := s.clients[origin]
	if c == nil {
		if c, err = s.NewClient(u); err != nil {
			return nil, unsupported
		}
		s.clients[origin] = c
	}
	// The protocol adds a little to a pack, whose own limit must be the one
	// that is reached.
	limit := s.RepoBytes + s.RepoBytes/16 + 1<<20
	host, err := gitea.New(gitrepo.Remote{URL: u, HTTP: c.HTTPClient(limit), Credential: credential})
	if err != nil {
		return nil, unsupported
	}
	return host, nil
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
		return clusterReading{}, &retryError{reason: reasonDiscovery, detail: cause(err)}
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

// renderDeployPaths renders each deploy path in both trees. It stops at the
// first that goes over a limit, which fails the whole render.
func (s *Step) renderDeployPaths(ctx context.Context, affected []v1alpha1.DeployPath, known *progress) ([]preview.Outcome, error) {
	cluster, err := s.readCluster(ctx)
	if err != nil {
		return nil, err
	}
	outcomes := make([]preview.Outcome, len(affected))
	for i, d := range affected {
		outcomes[i].DeployPath = d
	}
	for i := range outcomes {
		if err := s.checkMode(ctx); err != nil {
			return nil, err
		}
		o := &outcomes[i]
		o.Requests, o.Err = s.renderDeployPath(ctx, o.DeployPath, cluster, known)
		var retry *retryError
		if errors.As(o.Err, &retry) {
			return nil, retry
		}
		var limit *render.LimitError
		if errors.As(o.Err, &limit) {
			s.Metrics.limits.WithLabelValues(string(limit.Limit)).Inc()
			break
		}
	}
	return outcomes, nil
}

func (s *Step) renderDeployPath(ctx context.Context, d v1alpha1.DeployPath, cluster clusterReading, known *progress) ([]v1alpha1.RenderedRequest, error) {
	var renders [2][]unstructured.Unstructured
	for i, tree := range []string{baseDir, headDir} {
		objects, err := s.renderTree(ctx, tree, d, cluster, known)
		if err != nil {
			return nil, err
		}
		renders[i] = objects
	}
	requests, err := preview.Diff(d, renders[0], renders[1], cluster.Cluster, s.Status)
	if errors.As(err, new(*render.UnrenderableError)) {
		// The error may only mean that the kind's group couldn't be read.
		for _, o := range slices.Concat(renders[0], renders[1]) {
			if gv := o.GroupVersionKind().GroupVersion(); cluster.unread[gv] != nil {
				return nil, &retryError{reason: reasonDiscovery, detail: gv.String()}
			}
		}
	}
	return requests, err
}

func (s *Step) renderTree(ctx context.Context, tree string, d v1alpha1.DeployPath, cluster clusterReading, known *progress) ([]unstructured.Unstructured, error) {
	started := time.Now()
	objects, err := s.Sandbox.Render(ctx, sandbox.Request{Tree: s.path(tree), DeployPath: d, Capabilities: cluster.Capabilities(), Limits: s.Limits})
	switch {
	case err == nil, errors.As(err, new(*render.UnrenderableError)), errors.As(err, new(*render.LimitError)):
		s.Metrics.duration.WithLabelValues(string(d.Tool)).Observe(time.Since(started).Seconds())
		return objects, err
	case !errors.Is(err, sandbox.ErrInterrupted):
		return nil, &retryError{reason: reasonSandbox, detail: cause(err)}
	}
	if known.interruptions++; known.interruptions < maxInterruptions {
		return nil, &retryError{reason: reasonInterrupted, detail: fmt.Sprintf("%d of %d", known.interruptions, maxInterruptions)}
	}
	return nil, &render.LimitError{Limit: render.LimitMemory}
}
