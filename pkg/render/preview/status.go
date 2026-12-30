package preview

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/render"
)

// Reasons of a Failed render (GitOps §5.1, §8.3).
const (
	ReasonTooLarge     = "TooLarge"
	reasonSandboxLimit = "SandboxLimit"
)

// Outcome is what came of one affected deploy path: Requests, or Err from
// rendering or from Diff.
type Outcome struct {
	DeployPath v1alpha1.DeployPath
	Requests   []v1alpha1.RenderedRequest
	Err        error
}

// Status completes status, which holds the head tree, the renderer version and
// the time, with the outcomes of all affected deploy paths in order.
//
// A limit makes the whole render Failed, so a caller can stop at the first and
// leave the remaining outcomes without Requests and Err. An Err that says
// nothing about the proposal, such as a sandbox that is down, is returned:
// there is no status to record.
func Status(status v1alpha1.RenderStatus, outcomes []Outcome, limits Limits) (v1alpha1.RenderStatus, error) {
	status.Phase, status.Reason, status.DeployPaths, status.Requests = v1alpha1.RenderPhaseRendered, "", nil, nil
	failed := ""
	for _, o := range outcomes {
		d := unrendered(o.DeployPath)
		var unrenderable *render.UnrenderableError
		var limit *render.LimitError
		switch {
		case o.Err == nil:
			d.Rendered = new(true)
			for _, r := range o.Requests {
				d.RequestIndexes = append(d.RequestIndexes, int64(len(status.Requests)))
				status.Requests = append(status.Requests, r)
			}
		case errors.As(o.Err, &unrenderable):
			status.Phase = v1alpha1.RenderPhaseUnrenderable
			d.Rendered, d.Reason = new(false), unrenderable.Message
		case errors.As(o.Err, &limit):
			failed = reasonSandboxLimit
			d.Rendered, d.Reason = new(false), limit.Error()
		case errors.Is(o.Err, ErrTooLarge):
			if failed == "" {
				failed = ReasonTooLarge
			}
		default:
			return v1alpha1.RenderStatus{}, fmt.Errorf("deploy path %q: %w", o.DeployPath.Name, o.Err)
		}
		status.DeployPaths = append(status.DeployPaths, d)
	}
	if failed == "" {
		encoded, err := json.Marshal(status)
		if err != nil {
			return v1alpha1.RenderStatus{}, err
		}
		if len(status.Requests) > limits.Requests || len(status.DeployPaths) > MaxDeployPaths || len(encoded) > limits.Bytes {
			failed = ReasonTooLarge
		}
	}
	if failed == "" {
		return status, nil
	}
	return Fail(status, failed), nil
}

// Fail makes a completed status Failed for reason. The deploy paths stay, with
// the error of each that has one.
func Fail(status v1alpha1.RenderStatus, reason string) v1alpha1.RenderStatus {
	status.Phase, status.Reason, status.Requests = v1alpha1.RenderPhaseFailed, reason, nil
	status.DeployPaths = slices.Clone(status.DeployPaths[:min(len(status.DeployPaths), MaxDeployPaths)])
	for i := range status.DeployPaths {
		d := &status.DeployPaths[i]
		d.RequestIndexes = nil
		// The path may not have been rendered at all.
		if d.Reason == "" {
			d.Rendered = nil
		}
	}
	return status
}

// Failed completes status for a render that stopped for reason before it got
// to the affected deploy paths.
func Failed(status v1alpha1.RenderStatus, reason string, affected []v1alpha1.DeployPath) v1alpha1.RenderStatus {
	status.Phase, status.Reason, status.DeployPaths, status.Requests = v1alpha1.RenderPhaseFailed, reason, nil, nil
	for _, d := range affected[:min(len(affected), MaxDeployPaths)] {
		status.DeployPaths = append(status.DeployPaths, unrendered(d))
	}
	return status
}

func unrendered(d v1alpha1.DeployPath) v1alpha1.RenderedDeployPath {
	return v1alpha1.RenderedDeployPath{Name: d.Name, Tool: d.Tool, Namespace: d.Namespace}
}
