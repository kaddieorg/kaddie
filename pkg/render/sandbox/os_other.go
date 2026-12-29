//go:build !linux

package sandbox

import "os/exec"

// The container runs Linux. Elsewhere, for tests, a render has no hard memory
// limit, and only the child itself is killed.

func limitMemory(int64) error { return nil }

func runGroup(cmd *exec.Cmd) error { return cmd.Run() }

func killed(*exec.ExitError) bool { return false }
