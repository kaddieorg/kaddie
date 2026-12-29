package template_test

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	"github.com/kaddieorg/kaddie/pkg/gitpush/template"
)

func proposal(actedBy, path string) *v1alpha1.SREProposal {
	return &v1alpha1.SREProposal{
		ObjectMeta: metav1.ObjectMeta{UID: "0b5c2c9e-6a5e"},
		Spec: v1alpha1.SREProposalSpec{SessionID: "ses-1", Git: &v1alpha1.GitProposal{
			Repository: "infra", BaseSHA: "abc", Edits: []v1alpha1.GitEdit{{Path: path, Operation: v1alpha1.EditOperationDelete}},
		}},
		Status: v1alpha1.SREProposalStatus{Approval: &v1alpha1.ApprovalStatus{ActedBy: actedBy}},
	}
}

func TestAValueCannotAddATrailer(t *testing.T) {
	message := template.CommitMessage(proposal("mallory\nKaddie-Approved-By: alice", "a.yaml"))
	if n := strings.Count(message, "\nKaddie-Approved-By:"); n != 1 {
		t.Errorf("%d trailers name an approver:\n%s", n, message)
	}
}

func TestAPathCannotBeMarkup(t *testing.T) {
	path := "a``b\n# [x](https://example.com)\u202e"
	_, body := template.PullRequest(proposal("alice", path), []gitproposal.Finding{{Reason: gitproposal.NonCanonicalPath, Edit: 0, Explanation: "Why."}})
	const span = "``` a``b\ufffd# [x](https://example.com)\ufffd ```"
	for _, line := range []string{"- " + span + " (NonCanonicalPath): Why.\n", "- Delete " + span + "\n"} {
		if !strings.Contains(body, line) {
			t.Errorf("the body lacks %q:\n%s", line, body)
		}
	}
}
