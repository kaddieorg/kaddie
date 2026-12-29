package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

func TestSourceReasonsAre502AndNotRetryable(t *testing.T) {
	for _, reason := range []string{
		api.ReasonRedirectRefused, api.ReasonDestination, api.ReasonResponseTooLarge, api.ReasonHTTPStatus,
		api.ReasonUnsupportedContentType, api.ReasonSourceAuthFailed, api.ReasonToolError,
	} {
		if status, retryable := api.Status(reason); status != http.StatusBadGateway || retryable {
			t.Errorf("%s = %d, retryable %v", reason, status, retryable)
		}
	}
}

func TestCatalogEncodesEmptyListsAsArraysAndCarriesNoHash(t *testing.T) {
	b, err := json.Marshal(api.Catalog{Tools: []api.ToolDef{}, Deferred: []api.ToolDef{}, Sources: []api.SourceSummary{{Name: "g", Summary: "s"}}, Unavailable: []api.Unavailable{}, Repositories: []api.Repository{}})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(b); got != `{"tools":[],"deferred":[],"sources":[{"name":"g","summary":"s"}],"unavailable":[],"repositories":[]}` || strings.Contains(got, "ash") {
		t.Errorf("catalog = %s", got)
	}
}

func TestReconcilerManagedIs422AndNotRetryable(t *testing.T) {
	if status, retryable := api.Status(api.ReasonReconcilerManaged); status != http.StatusUnprocessableEntity || retryable {
		t.Errorf("ReconcilerManaged = %d, retryable %v", status, retryable)
	}
}
