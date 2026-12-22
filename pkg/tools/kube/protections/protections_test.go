package protections_test

import (
	"context"
	"strings"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/internal/kubetest"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/protections"
)

func TestGetProtections_RendersTheWholeCatalogueInOrder(t *testing.T) {
	res, err := kubetest.Run(protections.Tools(), "get_protections", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	last := -1
	for _, p := range proposal.Protections() {
		for _, want := range []string{p.Group + ": " + p.Summary, "Reason " + string(p.Reason) + ": " + p.Explanation} {
			i := strings.Index(res.Content, want)
			if i < 0 {
				t.Fatalf("the rendering lacks %q", want)
			}
			if i < last {
				t.Errorf("%q is out of catalogue order", want)
			}
			last = i
		}
	}
	if !strings.Contains(res.Content, "exception is ConnectSubresource") {
		t.Error("the rendering doesn't say propose always refuses a connect subresource")
	}
	if !strings.Contains(res.Content, "version "+proposal.ProtectionsVersion) {
		t.Error("the protections version is not named")
	}
	if res.ContentType != "text/plain" {
		t.Errorf("content type %q", res.ContentType)
	}
}

func TestGetProtections_IsDeterministicAndReadsNothing(t *testing.T) {
	b := protections.Tools()[0]
	first, err := b.Handle(context.Background(), catalog.Call{})
	if err != nil {
		t.Fatal(err)
	}
	second, _ := b.Handle(context.Background(), catalog.Call{})
	if first.Content != second.Content {
		t.Error("two calls rendered differently")
	}
	if first.ClusterWide || len(first.Namespaces) != 0 || len(first.Objects) != 0 {
		t.Errorf("attribution = %+v, want none", first.Attribution)
	}
	if first.Namespaces == nil || first.Objects == nil {
		t.Error("attribution slices must be empty arrays, not null")
	}
}

func TestGetProtections_TakesNoArguments(t *testing.T) {
	if _, err := kubetest.Run(protections.Tools(), "get_protections", `{"kind":"x"}`); kubetest.Reason(err) != "InvalidArguments" {
		t.Errorf("an argument: err = %v, want InvalidArguments", err)
	}
}
