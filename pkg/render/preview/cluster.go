// Package preview turns the renders of a Git proposal into its status.render:
// the API requests that lead from the render before the edits to the one
// after them (GitOps §8.2). The requests are shown and never sent.
package preview

import (
	"path"
	"slices"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kaddieorg/kaddie/pkg/render"
)

// Cluster is one reading of API discovery.
type Cluster struct {
	capabilities render.Capabilities
	resources    map[schema.GroupVersionKind]metav1.APIResource
}

// NewCluster takes the API server's gitVersion and what
// ServerGroupsAndResources returned.
func NewCluster(kubeVersion string, groups []*metav1.APIGroup, lists []*metav1.APIResourceList) Cluster {
	c := Cluster{resources: map[schema.GroupVersionKind]metav1.APIResource{}}
	var versions []string
	for _, g := range groups {
		for _, v := range g.Versions {
			versions = append(versions, v.GroupVersion)
		}
	}
	for _, list := range lists {
		gv, err := schema.ParseGroupVersion(list.GroupVersion)
		if err != nil {
			continue
		}
		for _, r := range list.APIResources {
			// Helm gives charts the kinds of subresources as well.
			versions = append(versions, path.Join(list.GroupVersion, r.Kind))
			gvk := gv.WithKind(r.Kind)
			if _, known := c.resources[gvk]; !known && !strings.Contains(r.Name, "/") {
				c.resources[gvk] = r
			}
		}
	}
	slices.Sort(versions)
	c.capabilities = render.Capabilities{KubeVersion: kubeVersion, APIVersions: slices.Compact(versions)}
	return c
}

// Capabilities are what the cluster's charts see.
func (c Cluster) Capabilities() render.Capabilities { return c.capabilities }
