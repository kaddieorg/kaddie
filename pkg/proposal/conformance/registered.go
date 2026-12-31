package conformance

import (
	"fmt"
	"regexp"
	"strconv"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
)

var entryIndex = regexp.MustCompile(`"/spec/repositories/([0-9]+)/name"`)

// Registered returns the repositories that an SREConfig must hold for p to be
// carried out on it: the entry whose deploy paths a repository proposal
// replaces, at its index, or none.
func Registered(p *v1alpha1.SREProposal) []v1alpha1.Repository {
	change, ok := proposal.RepositoryOf(p)
	if !ok || change.Add != nil {
		return nil
	}
	index, err := strconv.Atoi(entryIndex.FindStringSubmatch(p.Spec.API.Requests[0].Body)[1])
	if err != nil {
		return nil
	}
	out := make([]v1alpha1.Repository, index+1)
	for i := range out {
		name := fmt.Sprintf("entry-%d", i)
		out[i] = v1alpha1.Repository{Name: name, URL: "https://git.example.com/" + name + ".git", TargetBranch: "main",
			DeployPaths: []v1alpha1.DeployPath{{Name: name, Path: name, Tool: "Plain"}}}
	}
	out[index].Name = change.Name
	return out
}
