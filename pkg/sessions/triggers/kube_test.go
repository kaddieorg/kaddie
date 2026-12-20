package triggers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/kaddieorg/kaddie/pkg/sessions/triggers"
)

func TestKubeAccessGivesUpOnAnAPIServerThatNeverAnswers(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)
	cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := triggers.KubeAccess{Client: cs}.CanListWatch(context.Background(), podsGVR)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a review that timed out answered without an error")
		}
	case <-time.After(15 * time.Second):
		t.Fatal("CanListWatch waited 15s on a stalled access review; the evaluator's loop would hang")
	}
}
