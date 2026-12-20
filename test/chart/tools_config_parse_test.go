package chart

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/kaddieorg/kaddie/pkg/tools/config"
)

// TestToolsRenderedConfigParses renders every values example in docs/tools.md,
// one with every TLS form, and the default values, and hands the ConfigMap's
// config.yaml to the parser kaddie-tools runs at startup and on reload: the
// chart and kaddie-tools agree on the config.yaml contract.
func TestToolsRenderedConfigParses(t *testing.T) {
	cases := docsExamples(t)
	cases["tls"] = tlsSources
	cases["defaults"] = ""
	for name, values := range cases {
		t.Run(name, func(t *testing.T) {
			var args []string
			if values != "" {
				args = valuesFile(t, values)
			}
			objs := render(t, chartDir, args...)
			cm := find(objs, "ConfigMap", "kaddie-tools")
			if cm == nil {
				t.Fatal("no kaddie-tools ConfigMap")
			}
			raw, _, _ := unstructured.NestedString(cm.Object, "data", "config.yaml")
			cfg, err := config.Parse([]byte(raw))
			if err != nil {
				t.Fatalf("kaddie-tools refuses the rendered config.yaml: %v\n%s", err, raw)
			}
			rendered := asSlice(toolsConfigOf(t, objs)["sources"])
			if len(cfg.Sources) != len(rendered) {
				t.Errorf("parsed %d sources, the ConfigMap has %d", len(cfg.Sources), len(rendered))
			}
		})
	}
}
