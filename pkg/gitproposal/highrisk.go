package gitproposal

import (
	"path"
	"slices"
	"strings"
)

// highRiskPaths are the built-in high-risk paths of GitOps §7.3. A pattern
// ending in /** is a directory at the root of the repository; any other is a
// file name in any directory.
var highRiskPaths = []struct {
	patterns    []string
	explanation string
}{
	{
		patterns: []string{
			".github/**", ".gitlab/**", ".gitea/**", ".forgejo/**", ".circleci/**", ".tekton/**", ".buildkite/**", ".woodpecker/**",
			".gitlab-ci.yml", "Jenkinsfile*", "azure-pipelines*.yml", "azure-pipelines*.yaml", ".drone.yml", ".woodpecker.yml", ".travis.yml", "bitbucket-pipelines.yml",
		},
		explanation: "The edit touches a CI/CD definition. That could run code with the pipeline's credentials, as soon as the branch is pushed on some systems.",
	},
	{
		patterns:    []string{"CODEOWNERS"},
		explanation: "The edit touches CODEOWNERS, which decides who must review a change.",
	},
	{
		patterns:    []string{".gitattributes", ".gitmodules", ".gitignore"},
		explanation: "The edit touches a git configuration file. That could change what git stores, fetches or shows in a diff.",
	},
	{
		patterns:    []string{".sops.yaml", ".sops.yml", ".git-crypt/**", ".gitsecret/**"},
		explanation: "The edit touches the configuration of a secret tool. That could change who can decrypt the repository's secrets.",
	},
}

// HighRiskPaths returns the patterns of the built-in high-risk paths, for
// telling the model which paths to avoid.
func HighRiskPaths() []string {
	var out []string
	for _, h := range highRiskPaths {
		out = append(out, h.patterns...)
	}
	return out
}

// highRisk returns the explanation of the high-risk pattern that a canonical
// path matches, or "".
func highRisk(p string) string {
	for _, h := range highRiskPaths {
		if slices.ContainsFunc(h.patterns, func(pattern string) bool { return pathMatches(pattern, p) }) {
			return h.explanation
		}
	}
	return ""
}

func pathMatches(pattern, p string) bool {
	if dir, ok := strings.CutSuffix(pattern, "/**"); ok {
		return p == dir || strings.HasPrefix(p, dir+"/")
	}
	ok, _ := path.Match(pattern, path.Base(p))
	return ok
}
