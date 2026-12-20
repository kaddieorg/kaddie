package mcp

import (
	"time"

	"github.com/kaddieorg/kaddie/pkg/tools/registry"
)

// NewForTest is New with the re-list interval and backoff a test sets.
func NewForTest(relist, backoffMin, backoffMax time.Duration) registry.Factory {
	return func(env registry.Env) (registry.Source, error) {
		return newSource(env, relist, backoffMin, backoffMax), nil
	}
}
