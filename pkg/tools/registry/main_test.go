package registry_test

import (
	"testing"

	"github.com/kaddieorg/kaddie/pkg/tools/config"
)

// mountRoot makes a temporary directory the root the sources' Secrets and CA
// bundles mount under, as the chart's /var/run/secrets/kaddie/sources is,
// for the rest of the test.
func mountRoot(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(config.SetSourcesRootForTest(dir))
	return dir
}
