package mcp

import (
	"time"

	"github.com/kaddieorg/kaddie/pkg/tools/registry"
)

// Timing is when a test's Source re-lists.
type Timing struct {
	Relist, BackoffMin, BackoffMax, ListChangedGap time.Duration
}

// NewForTest is New with the timing a test sets.
func NewForTest(t Timing) registry.Factory {
	return func(env registry.Env) (registry.Source, error) {
		return newSource(env, timing{relistEvery: t.Relist, backoffMin: t.BackoffMin, backoffMax: t.BackoffMax, listChangedGap: t.ListChangedGap}), nil
	}
}
