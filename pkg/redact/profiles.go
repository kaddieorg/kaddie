package redact

import (
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"
)

// profile is step 2 for one kind: the built-in rules of base §10.3. It
// replaces values in obj, marks kept fields with s.keep, and returns an error
// (a stageParse failure) only when a parsed embedded document can't be
// re-serialized.
type profile func(s *run, obj map[string]any) error

func gk(group, kind string) schema.GroupKind { return schema.GroupKind{Group: group, Kind: kind} }

// podSpecPaths locate the pod spec of every kind that embeds one.
var podSpecPaths = map[schema.GroupKind]string{
	gk("", "Pod"):                        "spec",
	gk("", "PodTemplate"):                "template.spec",
	gk("", "ReplicationController"):      "spec.template.spec",
	gk("apps", "ReplicaSet"):             "spec.template.spec",
	gk("apps", "Deployment"):             "spec.template.spec",
	gk("apps", "StatefulSet"):            "spec.template.spec",
	gk("apps", "DaemonSet"):              "spec.template.spec",
	gk("batch", "Job"):                   "spec.template.spec",
	gk("batch", "CronJob"):               "spec.jobTemplate.spec.template.spec",
	gk("argoproj.io", "Rollout"):         "spec.template.spec",
	gk("serving.knative.dev", "Service"): "spec.template.spec",
}

// profiles is the compiled-in table, one entry per kind of base §10.3. No
// configuration adds, removes or changes an entry.
var profiles = buildProfiles()

func buildProfiles() map[schema.GroupKind]profile {
	p := map[schema.GroupKind]profile{
		gk("", "Secret"): profileOf(rules{
			on("data", tagBase64Values(ClassSecretData)),
			on("stringData", tagValues(ClassSecretData)),
		}),
		gk("", "ConfigMap"): profileOf(rules{
			on("data", configData),
			on("binaryData", tagBase64Values(ClassBinaryData)),
		}),

		gk("argoproj.io", "Application"):    profileOf(argoSources("spec")),
		gk("argoproj.io", "ApplicationSet"): profileOf(argoSources("spec"), argoSources("spec.template.spec")),

		gk("argoproj.io", "Workflow"):                profileOf(workflowSpec("spec"), workflowStatus()),
		gk("argoproj.io", "WorkflowTemplate"):        profileOf(workflowSpec("spec")),
		gk("argoproj.io", "ClusterWorkflowTemplate"): profileOf(workflowSpec("spec")),
		gk("argoproj.io", "CronWorkflow"):            profileOf(workflowSpec("spec.workflowSpec")),

		gk("argoproj.io", "AnalysisTemplate"):        profileOf(analysisRules),
		gk("argoproj.io", "ClusterAnalysisTemplate"): profileOf(analysisRules),

		gk("helm.toolkit.fluxcd.io", "HelmRelease"): profileOf(rules{
			on("spec", field("values", walkValue)),
			on("spec.postRenderers[].kustomize.patches[]", field("patch", parseWalk)),
		}),
		gk("kustomize.toolkit.fluxcd.io", "Kustomization"): profileOf(rules{
			on("spec.postBuild.substitute", keyedValues(ClassKey)),
		}),

		// extraArgs are a helm or kubectl command line. Their keys are the names
		// of chart values, so a key alone redacts nothing.
		gk("kaddie.org", "SREConfig"): profileOf(rules{
			on("spec.repositories[].deployPaths[].extraArgs", argvByShape),
		}),

		gk("tekton.dev", "PipelineRun"): profileOf(tektonParams, tektonSteps),
		gk("tekton.dev", "TaskRun"):     profileOf(tektonParams, tektonSteps),

		gk("keda.sh", "ScaledObject"): profileOf(kedaRules),
		gk("keda.sh", "ScaledJob"):    profileOf(kedaRules),

		gk("monitoring.coreos.com", "AlertmanagerConfig"): profileOf(rules{
			on("spec.receivers", tagURLFields(ClassWebhookURL)),
		}),

		gk("opentelemetry.io", "OpenTelemetryCollector"): profileOf(rules{
			on("spec", field("config", parseWalk)),
			on("spec.env[]", envEntry),
		}),

		gk("grafana.integreatly.org", "GrafanaDatasource"): profileOf(rules{
			on("spec.datasource.secureJsonData", tagValues(ClassSecretData)),
		}),

		gk("external-secrets.io", "SecretStore"):        profileOf(secretStoreRules),
		gk("external-secrets.io", "ClusterSecretStore"): profileOf(secretStoreRules),

		gk("bitnami.com", "SealedSecret"): profileOf(rules{
			on("spec", field("encryptedData", keepValue)),
		}),

		gk("acme.cert-manager.io", "Challenge"): profileOf(rules{
			on("spec", tagFields(ClassKey, "key", "token")),
		}),
	}
	for kind, podSpec := range podSpecPaths {
		p[kind] = profileOf(podSpecRules(podSpec))
	}
	return p
}

// crossplaneGroupSuffixes mark the Crossplane and Upbound groups. Their
// managed resources share one profile whatever their kind.
var crossplaneGroupSuffixes = []string{".crossplane.io", ".upbound.io"}

// profileFor returns the profile for gk, if the table has one.
func profileFor(gk schema.GroupKind) (profile, bool) {
	if p, ok := profiles[gk]; ok {
		return p, true
	}
	for _, suffix := range crossplaneGroupSuffixes {
		if strings.HasSuffix(gk.Group, suffix) {
			return crossplaneManaged, true
		}
	}
	return nil, false
}

// crossplaneManaged walks spec.forProvider and status.atProvider with the key
// rule on every map key.
var crossplaneManaged = profileOf(rules{
	on("spec", field("forProvider", walkValue)),
	on("status", field("atProvider", walkValue)),
})

// configData is the ConfigMap data rule applied to the data map.
func configData(s *run, v any, _ path) error {
	if m, ok := v.(map[string]any); ok {
		for k, c := range m {
			if text, ok := c.(string); ok {
				m[k] = s.configValue(k, text)
			}
		}
	}
	return nil
}

func argv(s *run, v any, _ path) error {
	s.argv(v, s.keyRule)
	return nil
}

func argvByShape(s *run, v any, _ path) error {
	s.argv(v, s.shapeRule)
	return nil
}

func applyRules(rs rules) action {
	return func(s *run, v any, at path) error { return rs.apply(s, v, at) }
}

// handlerRules cover a probe or lifecycle hook: an exec command, and the
// headers of an httpGet.
var handlerRules = rules{
	on("exec.command", argv),
	on("httpGet.httpHeaders[]", nameValue("name", ClassHeader)),
}

// containerRules are the pod-spec container rules.
var containerRules = rules{
	on("env[]", envEntry),
	on("command", argv),
	on("args", argv),
	on("livenessProbe", applyRules(handlerRules)),
	on("readinessProbe", applyRules(handlerRules)),
	on("startupProbe", applyRules(handlerRules)),
	on("lifecycle.postStart", applyRules(handlerRules)),
	on("lifecycle.preStop", applyRules(handlerRules)),
}

// containerAt applies the container rules to every container at selector.
func containerAt(selector string) rule { return on(selector, applyRules(containerRules)) }

// podSpecRules are the container rules for the three container lists of the
// pod spec at prefix.
func podSpecRules(prefix string) rules {
	return rules{
		containerAt(prefix + ".containers[]"),
		containerAt(prefix + ".initContainers[]"),
		containerAt(prefix + ".ephemeralContainers[]"),
	}
}

var nameValueKey = nameValue("name", ClassKey)

// argoSources are the Argo CD source rules for the spec at prefix: its
// source and every one of its sources.
func argoSources(prefix string) rules {
	var rs rules
	for _, src := range []string{prefix + ".source", prefix + ".sources[]"} {
		rs = append(rs, rules{
			on(src+".helm", field("values", parseWalk)),
			on(src+".helm", field("valuesObject", walkValue)),
			on(src+".helm.parameters[]", nameValueKey),
			on(src+".plugin.env[]", nameValue("name", ClassEnv)),
		}...)
	}
	return rs
}

// workflowTemplateRules are the Argo Workflows rules for the template at
// prefix: its parameters, and its containers under the pod-spec container
// rules.
func workflowTemplateRules(prefix string) rules {
	return rules{
		on(prefix+".inputs.parameters[]", nameValueKey),
		on(prefix+".outputs.parameters[]", nameValueKey),
		on(prefix+".dag.tasks[].arguments.parameters[]", nameValueKey),
		on(prefix+".steps[][].arguments.parameters[]", nameValueKey),
		containerAt(prefix + ".container"),
		containerAt(prefix + ".script"),
		containerAt(prefix + ".containerSet.containers[]"),
		containerAt(prefix + ".initContainers[]"),
		containerAt(prefix + ".sidecars[]"),
	}
}

// workflowSpec are the Argo Workflows rules for the workflow spec at prefix.
func workflowSpec(prefix string) rules {
	return append(rules{on(prefix+".arguments.parameters[]", nameValueKey)}, workflowTemplateRules(prefix+".templates[]")...)
}

// workflowStatus are the rules for what a running Workflow records.
func workflowStatus() rules {
	return append(rules{
		on("status.nodes.*.outputs.parameters[]", nameValueKey),
	}, workflowTemplateRules("status.storedTemplates.*")...)
}

var analysisRules = rules{
	on("spec.args[]", nameValueKey),
	on("spec.metrics[].provider.web.headers[]", nameValue("key", ClassHeader)),
}

var tektonParams = rules{
	on("spec.params[]", nameValueKey),
	on("status.results[]", nameValueKey),
	on("status.pipelineResults[]", nameValueKey),
}

// tektonSteps are the pod-spec container rules for the embedded steps of a
// TaskRun and of the tasks a PipelineRun embeds.
var tektonSteps = func() rules {
	var rs rules
	for _, taskSpec := range []string{
		"spec.taskSpec", "status.taskSpec",
		"spec.pipelineSpec.tasks[].taskSpec", "spec.pipelineSpec.finally[].taskSpec",
		"status.pipelineSpec.tasks[].taskSpec", "status.pipelineSpec.finally[].taskSpec",
	} {
		rs = append(rs, containerAt(taskSpec+".steps[]"), containerAt(taskSpec+".sidecars[]"))
	}
	return rs
}()

var kedaRules = rules{
	on("spec.triggers[].metadata", keyedValues(ClassKey)),
}

var secretStoreRules = rules{
	on("spec", field("provider", walkValue)),
}
