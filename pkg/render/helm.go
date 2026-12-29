package render

import (
	"cmp"
	"fmt"
	"slices"

	"helm.sh/helm/v4/pkg/chart/common"
	helmcmd "helm.sh/helm/v4/pkg/cmd"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/render/internal/capped"
)

func helm(dir string, d v1alpha1.DeployPath, caps Capabilities, limits Limits) ([]unstructured.Unstructured, error) {
	kube, err := common.ParseKubeVersion(caps.KubeVersion)
	if err != nil {
		return nil, fmt.Errorf("the Kubernetes version %q: %w", caps.KubeVersion, err)
	}
	// helm template can add API versions to its defaults, but not take away
	// the ones this cluster doesn't serve.
	previous := common.DefaultCapabilities
	defer func() { common.DefaultCapabilities = previous }()
	version := previous.HelmVersion
	version.Version = moduleVersion(helmModule)
	common.DefaultCapabilities = &common.Capabilities{
		KubeVersion: *kube,
		APIVersions: slices.Clone(caps.APIVersions),
		HelmVersion: version,
	}

	// Without a namespace, helm would look for one in the kubeconfig and in
	// the pod's ServiceAccount.
	args := append([]string{"template", ".", "--namespace", cmp.Or(d.Namespace, "default")}, d.ExtraArgs...)
	out := capped.Buffer{Max: limits.OutputBytes}
	err = inDir(dir, func() error {
		root, err := helmcmd.NewRootCmd(&out, args, func(bool) {})
		if err != nil {
			return err
		}
		template, _, err := root.Find(args[:1])
		if err != nil {
			return err
		}
		return execute(root, template, args, "output-dir")
	})
	if err != nil {
		return nil, Unrenderable(err)
	}
	return outputObjects(&out, limits)
}
