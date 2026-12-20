package registry_test

import (
	"os"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/tools/config"
)

// TestMain puts the source mount root at the temporary directory, where the
// tests mount Secrets and CA bundles.
func TestMain(m *testing.M) {
	config.SetSourcesRootForTest(os.TempDir())
	os.Exit(m.Run())
}
