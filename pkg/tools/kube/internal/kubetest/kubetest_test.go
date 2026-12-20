package kubetest_test

import (
	"testing"

	"github.com/kaddieorg/kaddie/pkg/tools/kube/discovery"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/internal/kubetest"
)

func TestTypes_SetStatusLeavesTheCallersListAlone(t *testing.T) {
	shared := []discovery.Type{kubetest.Readable("batch", "v1", "cronjobs", "CronJob", true)}
	kubetest.NewTypes(shared...).SetStatus("batch", "CronJob", discovery.TypeOnly)
	if shared[0].Status != discovery.Readable {
		t.Errorf("the caller's list changed: status = %q", shared[0].Status)
	}
}
