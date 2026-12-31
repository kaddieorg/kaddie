package chart

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// podTemplates returns every rendered object that carries a pod template.
func podTemplates(objs []*unstructured.Unstructured) []*unstructured.Unstructured {
	return ofKind(objs, "Deployment", "StatefulSet", "DaemonSet", "Job", "CronJob", "ReplicaSet")
}

func effectiveBool(pod, container map[string]any, key string) (bool, bool) {
	if v, ok := container[key].(bool); ok {
		return v, true
	}
	v, ok := pod[key].(bool)
	return v, ok
}

// TestPodsMeetTheRestrictedProfile walks every pod template the chart renders
// and holds each container to the restricted Pod Security Standard that the
// namespace enforces.
func TestPodsMeetTheRestrictedProfile(t *testing.T) {
	workloads := podTemplates(render(t, chartDir, withUI()...))
	if len(workloads) < 5 {
		t.Fatalf("%d workloads rendered, want at least the five components", len(workloads))
	}
	for _, w := range workloads {
		spec := podSpec(t, w)
		name := w.GetKind() + "/" + w.GetName()
		// kaddie-tools reads the cluster for the agent, so it alone gets the
		// token automounted (kaddie-tools tab §4.1).
		if want := w.GetName() == "kaddie-tools"; spec["automountServiceAccountToken"] != want {
			t.Errorf("%s: automountServiceAccountToken = %v, want %v", name, spec["automountServiceAccountToken"], want)
		}
		for _, k := range []string{"hostNetwork", "hostPID", "hostIPC"} {
			if spec[k] == true {
				t.Errorf("%s: %s is true", name, k)
			}
		}
		for _, v := range asSlice(spec["volumes"]) {
			if _, ok := v.(map[string]any)["hostPath"]; ok {
				t.Errorf("%s: a hostPath volume", name)
			}
		}
		psc, _ := spec["securityContext"].(map[string]any)
		var containers []any
		containers = append(containers, asSlice(spec["containers"])...)
		containers = append(containers, asSlice(spec["initContainers"])...)
		containers = append(containers, asSlice(spec["ephemeralContainers"])...)
		if len(containers) == 0 {
			t.Errorf("%s: no containers", name)
		}
		for _, c := range containers {
			c := c.(map[string]any)
			cn := name + "/" + c["name"].(string)
			csc, _ := c["securityContext"].(map[string]any)
			if v, _ := effectiveBool(psc, csc, "runAsNonRoot"); !v {
				t.Errorf("%s: runAsNonRoot is not true", cn)
			}
			if csc["allowPrivilegeEscalation"] != false {
				t.Errorf("%s: allowPrivilegeEscalation is not false", cn)
			}
			if csc["privileged"] == true {
				t.Errorf("%s: privileged", cn)
			}
			if csc["readOnlyRootFilesystem"] != true {
				t.Errorf("%s: readOnlyRootFilesystem is not true", cn)
			}
			if user, ok := csc["runAsUser"]; ok && toInt64(user) == 0 {
				t.Errorf("%s: runAsUser is 0", cn)
			}
			caps, _ := csc["capabilities"].(map[string]any)
			drop := asSlice(caps["drop"])
			if len(drop) != 1 || drop[0] != "ALL" {
				t.Errorf("%s: capabilities.drop = %v, want [ALL]", cn, drop)
			}
			if add := asSlice(caps["add"]); len(add) != 0 {
				t.Errorf("%s: capabilities.add = %v, want none", cn, add)
			}
			seccomp, ok := csc["seccompProfile"].(map[string]any)
			if !ok {
				seccomp, _ = psc["seccompProfile"].(map[string]any)
			}
			if seccomp["type"] != "RuntimeDefault" {
				t.Errorf("%s: seccompProfile = %v, want RuntimeDefault", cn, seccomp)
			}
		}
	}
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}
