// Package git is the git source type (kaddie-tools tab §7.4): the built-in
// tools list_repo_files and read_repo_file, which read the repositories
// registered in the SREConfig at the tip of their target branch.
//
// A tool takes a repository's name and a path, never a URL, a branch or a
// commit. The Service behind the tools finds the registration and the host's
// credential on every call, before it looks at anything it holds in memory
// or on disk, so removing either stops reads at once.
package git

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	"github.com/kaddieorg/kaddie/pkg/tools/config"
	"github.com/kaddieorg/kaddie/pkg/tools/registry"
	"github.com/kaddieorg/kaddie/pkg/tools/schema"
)

const (
	listDescription = "Lists the files at and below a path of a registered git repository, at the current tip of its target branch. " +
		"Returns JSON: tipSHA is the commit that was read, and each entry has its path from the repository's root, its kind (file, symlink or submodule) and, for a file, its size in bytes. " +
		"Symlinks and submodules are not followed. truncated is true when there are more entries than were returned: list a deeper path to see them."
	readDescription = "Returns the text of one file of a registered git repository, at the current tip of its target branch. " +
		"Encrypted files (SOPS, git-crypt), binary files and files over the size limit are refused."

	repositoryInput = `"repository":{"type":"string","minLength":1,"maxLength":63,"description":"The name the repository is registered under."}`

	listSchema = `{"type":"object","properties":{` + repositoryInput + `,` +
		`"path":{"type":"string","maxLength":1024,"description":"A directory or file, relative to the repository's root. An empty string is the root."}},` +
		`"required":["repository","path"],"additionalProperties":false}`
	readSchema = `{"type":"object","properties":{` + repositoryInput + `,` +
		`"path":{"type":"string","minLength":1,"maxLength":1024,"description":"The file, relative to the repository's root."}},` +
		`"required":["repository","path"],"additionalProperties":false}`
)

type source struct{ listing registry.Listing }

func (s *source) List() registry.Listing { return s.listing }

// Run returns at once: the tools come from code.
func (s *source) Run(context.Context, func()) {}

// Up is always true: the source has no host of its own, and a git host that
// stops answering fails the calls for its repositories only.
func (s *source) Up() bool { return true }

type arguments struct {
	Repository string `json:"repository"`
	Path       string `json:"path"`
}

// Factory is the git registry.Factory.
func (s *Service) Factory(env registry.Env) (registry.Source, error) {
	if s.cacheErr != nil {
		return nil, s.cacheErr
	}
	overrides := map[string]config.Tool{}
	for _, t := range env.Config.Tools {
		overrides[t.Name] = t
	}
	src := &source{}
	for _, tool := range []struct {
		name, description, schema string
		handle                    func(context.Context, arguments) (catalog.Result, error)
	}{
		{config.GitListRepoFiles, listDescription, listSchema, s.listFiles(env.Config)},
		{config.GitReadRepoFile, readDescription, readSchema, s.readFile(env.Config)},
	} {
		ov, overridden := overrides[tool.name]
		o, err := schema.ApplyOverlay(json.RawMessage(tool.schema), ov.Inputs)
		if err != nil {
			reason := api.AvailSchemaInvalid
			if errors.As(err, new(*schema.LoosensError)) {
				reason = api.AvailOverlayLoosens
			}
			env.Log.Warn("tool overlay refused", "tool", catalog.DisplayName(env.Config.Name, tool.name), "reason", reason, "error", err.Error())
			src.listing.Unavailable = append(src.listing.Unavailable, registry.Unavailable{Tool: tool.name, Reason: reason})
			continue
		}
		t := registry.Tool{
			Name: tool.name, Description: tool.description, InputSchema: o.Schema,
			Overridden: overridden, Overlaid: o.Changed,
			Handle: func(ctx context.Context, c catalog.Call) (catalog.Result, error) {
				args, err := schema.MergeFixed(c.Args, o.Fixed)
				if err != nil {
					return catalog.Result{}, api.NewError(api.ReasonInvalidArguments, err.Error())
				}
				var a arguments
				if err := json.Unmarshal(args, &a); err != nil {
					return catalog.Result{}, api.NewError(api.ReasonInvalidArguments, "repository and path must be strings")
				}
				return tool.handle(ctx, a)
			},
		}
		if ov.Description != "" {
			t.Description = ov.Description
		}
		src.listing.Tools = append(src.listing.Tools, t)
	}
	return src, nil
}

// listing is list_repo_files' result. The commit and the cut come first, so
// the model reads them before a long list.
type listing struct {
	TipSHA    string  `json:"tipSHA"`
	Truncated bool    `json:"truncated"`
	Entries   []entry `json:"entries"`
}

type entry struct {
	Path string       `json:"path"`
	Kind gitrepo.Kind `json:"kind"`
	// Size is set for files only, an empty one's too.
	Size *int64 `json:"size,omitempty"`
}

// listFiles stops before the source's maxResultBytes, so that the server
// never cuts the JSON.
func (s *Service) listFiles(cfg config.Source) func(context.Context, arguments) (catalog.Result, error) {
	return func(ctx context.Context, a arguments) (catalog.Result, error) {
		out := listing{Entries: []entry{}}
		empty, err := catalog.JSON(out)
		if err != nil {
			return catalog.Result{}, err
		}
		size := len(empty) + shaLength
		out.TipSHA, out.Truncated, err = s.List(ctx, a.Repository, a.Path, cfg.Options.MaxEntries, func(e gitrepo.Entry) bool {
			row := entry{Path: e.Path, Kind: e.Kind}
			if e.Kind == gitrepo.KindFile {
				row.Size = &e.Size
			}
			text, err := catalog.JSON(row)
			if err != nil {
				return false
			}
			if size += len(text) + len(","); size > cfg.Limits.MaxResultBytes {
				return false
			}
			out.Entries = append(out.Entries, row)
			return true
		})
		if err != nil {
			return catalog.Result{}, err
		}
		content, err := catalog.JSON(out)
		return catalog.Result{ContentType: "application/json", Content: content}, err
	}
}

func (s *Service) readFile(cfg config.Source) func(context.Context, arguments) (catalog.Result, error) {
	return func(ctx context.Context, a arguments) (catalog.Result, error) {
		f, err := s.Read(ctx, a.Repository, a.Path, int64(cfg.Options.MaxFileBytes))
		return catalog.Result{ContentType: "text/plain", Content: string(f.Content)}, err
	}
}
