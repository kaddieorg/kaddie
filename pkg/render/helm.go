package render

import (
	"cmp"
	"fmt"
	"maps"
	"slices"

	"github.com/spf13/cobra"
	"helm.sh/helm/v4/pkg/chart/common"
	helmcmd "helm.sh/helm/v4/pkg/cmd"
	"helm.sh/helm/v4/pkg/strvals"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/render/internal/capped"
)

func helm(dir string, d v1alpha1.DeployPath, caps Capabilities, limits Limits) (Result, error) {
	kube, err := common.ParseKubeVersion(caps.KubeVersion)
	if err != nil {
		return Result{}, fmt.Errorf("the Kubernetes version %q: %w", caps.KubeVersion, err)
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
	files := readFiles{}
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
		if err := execute(root, template, args, "output-dir"); err != nil {
			return err
		}
		return noteFlagFiles(files, template)
	})
	if err != nil {
		return Result{}, Unrenderable(err)
	}
	objects, err := outputObjects(&out, limits)
	if err != nil {
		return Result{}, err
	}
	return Result{Objects: objects, Files: slices.Sorted(maps.Keys(files))}, nil
}

// noteFlagFiles notes the files that the flags of template name. Helm opens
// them itself, and has read each of them if it succeeded.
func noteFlagFiles(files readFiles, template *cobra.Command) error {
	values, err := template.Flags().GetStringSlice("values")
	if err != nil {
		return err
	}
	for _, name := range values {
		files.note(name)
	}
	setFile, err := template.Flags().GetStringArray("set-file")
	if err != nil {
		return err
	}
	for _, value := range setFile {
		if _, err := strvals.ParseFile(value, func(name []rune) (any, error) {
			files.note(string(name))
			return "", nil
		}); err != nil {
			return err
		}
	}
	return nil
}
