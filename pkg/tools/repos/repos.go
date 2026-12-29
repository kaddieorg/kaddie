// Package repos serves list_repositories and list_deploy_paths (GitOps §13.1):
// what SREConfig/default registers, as it is at each call, redacted like any
// cluster read (base §10.3).
package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/attribution"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
)

// Git is what list_repositories asks kaddie-tools' git source.
type Git interface {
	Tip(ctx context.Context, repository string) (string, error)
	HasCredential(rawURL string) bool
}

type Redactor interface {
	RedactObject(ctx context.Context, gvk schema.GroupVersionKind, obj map[string]any) (map[string]any, error)
	RedactText(ctx context.Context, text string) (string, error)
}

type Deps struct {
	// Repositories reads the registered repositories, live.
	Repositories func(context.Context) ([]v1alpha1.Repository, error)
	Git          Git
	// GitCredentialsSecret is the name of the Secret with the git hosts'
	// credentials, for messages.
	GitCredentialsSecret string
	Redactor             Redactor
	Log                  *slog.Logger
}

const (
	tipsAtOnce = 4
	tipTimeout = 5 * time.Second
	// answerTime is kept back from the call's deadline, so that hosts that
	// don't answer cost their rows and never the whole result.
	answerTime = time.Second

	// listRepositoriesDescription takes the name of the git credentials Secret.
	listRepositoriesDescription = "List the git repositories registered in SREConfig. For each: name, url, targetBranch, " +
		"credential (whether the Secret %s has a key for its host), tipReadable (whether the tip of the target branch " +
		"can be read now) and tipSHA, or the reason and message why not. The git tools take the name. " +
		"Call it to see which repositories you can read, to find the one a reconciler's object is deployed from, " +
		"and to check a repository after it was registered. It says nothing about the git host's settings, such as branch protection."

	listDeployPathsDescription = "List the deploy paths of one registered git repository: for each the name, path, tool (Plain, Helm or Kustomize), " +
		"namespace and extraArgs, that is which directories are deployed to this cluster and how each is rendered. " +
		"Call it to find the files behind a deployed object, and before propose_repository changes the deploy paths, which replaces them all."
)

func Tools(d Deps) []catalog.Builtin {
	return []catalog.Builtin{
		{
			Def: api.ToolDef{
				WireName:    "list_repositories",
				Description: fmt.Sprintf(listRepositoriesDescription, d.GitCredentialsSecret),
				InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
			},
			Handle: d.listRepositories,
		},
		{
			Def: api.ToolDef{
				WireName:    "list_deploy_paths",
				Description: listDeployPathsDescription,
				InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{` +
					`"repository":{"type":"string","minLength":1,"maxLength":63,"description":"The name the repository is registered under."}},` +
					`"required":["repository"]}`),
			},
			Handle: d.listDeployPaths,
		},
	}
}

// Registered returns what the policy summary says about each registered
// repository, in the order of SREConfig.
func (d Deps) Registered(ctx context.Context) ([]api.Repository, error) {
	_, shown, err := d.read(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]api.Repository, len(shown))
	for i, r := range shown {
		out[i] = api.Repository{Name: r.Name, TargetBranch: r.TargetBranch, DeployPaths: make([]api.DeployPath, len(r.DeployPaths))}
		for j, p := range r.DeployPaths {
			out[i].DeployPaths[j] = api.DeployPath{Name: p.Name, Path: p.Path}
		}
	}
	return out, nil
}

type row struct {
	Name         string `json:"name"`
	URL          string `json:"url"`
	TargetBranch string `json:"targetBranch"`
	Credential   bool   `json:"credential"`
	TipReadable  bool   `json:"tipReadable"`
	TipSHA       string `json:"tipSHA,omitempty"`
	Reason       string `json:"reason,omitempty"`
	Message      string `json:"message,omitempty"`
}

func (d Deps) listRepositories(ctx context.Context, _ catalog.Call) (catalog.Result, error) {
	live, shown, err := d.read(ctx)
	if err != nil {
		return catalog.Result{}, err
	}
	tips := ctx
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		tips, cancel = context.WithDeadline(ctx, deadline.Add(-answerTime))
		defer cancel()
	}
	rows := make([]row, len(live))
	free := make(chan struct{}, tipsAtOnce)
	var wg sync.WaitGroup
	for i, r := range live {
		rows[i] = row{Name: shown[i].Name, URL: shown[i].URL, TargetBranch: shown[i].TargetBranch, Credential: d.Git.HasCredential(r.URL)}
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case free <- struct{}{}:
				defer func() { <-free }()
			case <-tips.Done():
			}
			d.readTip(tips, r.Name, &rows[i])
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return catalog.Result{}, err
	}
	for i := range rows {
		if rows[i].Message, err = d.Redactor.RedactText(ctx, rows[i].Message); err != nil {
			return catalog.Result{}, err
		}
	}
	return result(struct {
		Repositories []row `json:"repositories"`
	}{rows})
}

func (d Deps) readTip(ctx context.Context, repository string, into *row) {
	if ctx.Err() != nil {
		into.Reason, into.Message = api.ReasonTimeout, "the tip wasn't read: the call ran out of time before this repository's turn. Call again."
		return
	}
	ctx, cancel := context.WithTimeout(ctx, tipTimeout)
	defer cancel()
	sha, err := d.Git.Tip(ctx, repository)
	var refused *api.Error
	switch {
	case err == nil:
		into.TipReadable, into.TipSHA = true, sha
	case errors.As(err, &refused):
		into.Reason, into.Message = refused.Reason, refused.Message
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		into.Reason, into.Message = api.ReasonTimeout, "the git host didn't answer in time. Call again."
	default:
		text, rerr := d.Redactor.RedactText(ctx, err.Error())
		if rerr != nil {
			text = "(redaction failed)"
		}
		d.Log.Error("reading a repository's tip failed", "repository", repository, "error", text)
		into.Reason, into.Message = api.ReasonInternal, "internal error"
	}
}

func (d Deps) listDeployPaths(ctx context.Context, c catalog.Call) (catalog.Result, error) {
	var a struct {
		Repository string `json:"repository"`
	}
	if err := json.Unmarshal(c.Args, &a); err != nil {
		return catalog.Result{}, api.NewError(api.ReasonInvalidArguments, "arguments are not the described object")
	}
	live, shown, err := d.read(ctx)
	if err != nil {
		return catalog.Result{}, err
	}
	i := slices.IndexFunc(live, func(r v1alpha1.Repository) bool { return r.Name == a.Repository })
	if i < 0 {
		return catalog.Result{}, api.NewError(api.ReasonRepositoryNotRegistered, fmt.Sprintf("no repository named %q is registered", a.Repository))
	}
	return result(struct {
		Repository  string                `json:"repository"`
		DeployPaths []v1alpha1.DeployPath `json:"deployPaths"`
	}{shown[i].Name, append([]v1alpha1.DeployPath{}, shown[i].DeployPaths...)})
}

// read returns the registered repositories twice, entry for entry: as they
// are, for the git source, and as the model may see them.
func (d Deps) read(ctx context.Context) (live, shown []v1alpha1.Repository, err error) {
	if live, err = d.Repositories(ctx); err != nil {
		return nil, nil, fmt.Errorf("read the registered repositories: %w", err)
	}
	gvk := v1alpha1.GroupVersion.WithKind("SREConfig")
	cfg := &v1alpha1.SREConfig{Spec: v1alpha1.SREConfigSpec{Repositories: live}}
	cfg.SetGroupVersionKind(gvk)
	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(cfg)
	if err != nil {
		return nil, nil, err
	}
	if obj, err = d.Redactor.RedactObject(ctx, gvk, obj); err != nil {
		return nil, nil, err
	}
	var out v1alpha1.SREConfig
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj, &out); err != nil {
		return nil, nil, err
	}
	if len(out.Spec.Repositories) != len(live) {
		return nil, nil, errors.New("redaction changed the number of repositories")
	}
	return live, out.Spec.Repositories, nil
}

// result attributes to no namespace: both tools read the SREConfig only.
func result(v any) (catalog.Result, error) {
	content, err := catalog.JSON(v)
	if err != nil {
		return catalog.Result{}, err
	}
	return catalog.Result{ContentType: "application/json", Content: content, Attribution: attribution.None()}, nil
}
