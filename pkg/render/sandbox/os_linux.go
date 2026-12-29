package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

// limitMemory lets this process, and each it starts, map this many bytes more
// than the Go runtime has reserved by now. Go also reserves the address space of
// its heap before it uses it, so the heap can't grow past the limit.
//
// RLIMIT_DATA doesn't work: the kernel doesn't check it when Go turns reserved
// address space into memory.
func limitMemory(bytes int64) error {
	statm, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return err
	}
	var pages int64
	if _, err := fmt.Sscan(string(statm), &pages); err != nil {
		return err
	}
	size := uint64(pages*int64(os.Getpagesize()) + bytes) //nolint:gosec // G115: a sum of positive sizes.
	return syscall.Setrlimit(syscall.RLIMIT_AS, &syscall.Rlimit{Cur: size, Max: size})
}

// runGroup runs cmd in a process group and leaves none of the group behind.
func runGroup(cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	kill := func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.Cancel = kill
	err := cmd.Run()
	if cmd.Process != nil {
		_ = kill()
	}
	return err
}

// killed reports whether SIGKILL ended the process. When the server didn't
// send it, the kernel did, for memory.
func killed(exit *exec.ExitError) bool {
	status, ok := exit.Sys().(syscall.WaitStatus)
	return ok && status.Signaled() && status.Signal() == syscall.SIGKILL
}
