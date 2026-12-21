package graph

import "k8s.io/apimachinery/pkg/runtime"

func runtimeFromMap(m map[string]any, out any) error {
	return runtime.DefaultUnstructuredConverter.FromUnstructured(m, out)
}
