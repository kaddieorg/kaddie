package proposal_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/proposal/schema"
)

// A manifest names a kind and the catalogue names resources, so each resource
// the catalogue names must be found from its kind.
func TestEvaluateDeclaredFindsEveryResourceOfTheCatalogueByItsKind(t *testing.T) {
	kinds := map[string]string{
		"customresourcedefinitions": "CustomResourceDefinition", "apiservices": "APIService", "secrets": "Secret",
		"externalsecrets": "ExternalSecret", "clusterexternalsecrets": "ClusterExternalSecret", "secretstores": "SecretStore",
		"clustersecretstores": "ClusterSecretStore", "pushsecrets": "PushSecret", "sealedsecrets": "SealedSecret",
		"secretproviderclasses": "SecretProviderClass", "vaultauths": "VaultAuth", "vaultauthglobals": "VaultAuthGlobal",
		"vaultconnections": "VaultConnection", "vaultdynamicsecrets": "VaultDynamicSecret", "vaultpkisecrets": "VaultPKISecret",
		"vaultstaticsecrets": "VaultStaticSecret", "onepassworditems": "OnePasswordItem",
		"pods": "Pod", "replicationcontrollers": "ReplicationController", "deployments": "Deployment", "replicasets": "ReplicaSet",
		"statefulsets": "StatefulSet", "daemonsets": "DaemonSet", "jobs": "Job", "cronjobs": "CronJob",
		"applications": "Application", "applicationsets": "ApplicationSet", "appprojects": "AppProject",
		"kustomizations": "Kustomization", "helmreleases": "HelmRelease", "imagerepositories": "ImageRepository",
		"imagepolicies": "ImagePolicy", "imageupdateautomations": "ImageUpdateAutomation", "*": "GitRepository",
		// Subresources, which no manifest declares.
		"serviceaccounts/token": "", "certificatesigningrequests/approval": "",
	}
	for _, p := range proposal.Protections() {
		for _, r := range p.Rules {
			if len(r.APIGroups) == 0 {
				continue
			}
			for _, resource := range r.Resources {
				kind, known := kinds[resource]
				if !known {
					t.Errorf("%s: no kind for the resource %q", p.Reason, resource)
				}
				if kind == "" {
					continue
				}
				apiVersion := r.APIGroups[0] + "/v1"
				if r.APIGroups[0] == "" {
					apiVersion = "v1"
				}
				manifest := fmt.Sprintf(`{"apiVersion":%q,"kind":%q,"metadata":{"name":"x"},"spec":{"nodeName":"n"}}`, apiVersion, kind)
				findings := proposal.EvaluateDeclared([]gitproposal.ManifestChange{{After: json.RawMessage(manifest)}}, schema.Vendored())
				if len(findings) != 1 || findings[0].Reason != p.Reason {
					t.Errorf("%s %s: findings %v, want %s", apiVersion, kind, findings, p.Reason)
				}
			}
		}
	}
}
