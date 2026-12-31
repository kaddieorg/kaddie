package sandbox_test

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/render"
)

func misbehaveOnLinux(how string) {
	switch how {
	case "killed":
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		select {}
	case "leave a program behind":
		if err := os.WriteFile(misbehaviorFile, []byte("listen"), 0o600); err != nil {
			panic(err)
		}
		if err := exec.Command("/proc/self/exe", "again").Start(); err != nil {
			panic(err)
		}
		for !listening() {
			time.Sleep(10 * time.Millisecond)
		}
		fmt.Print(`{"objects":[]}`)
	case "listen":
		if _, err := net.Listen("unix", "left-behind"); err != nil {
			panic(err)
		}
		time.Sleep(time.Minute)
	}
}

func listening() bool {
	conn, err := net.Dial("unix", "left-behind")
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func TestGT36_ARenderOverTheMemoryLimitIsCutOff(t *testing.T) {
	client := start(t)
	req := request("", v1alpha1.DeployPath{Path: ".", Tool: "Helm"})
	req.Limits.MemoryBytes = 256 << 20
	for _, template := range []string{
		`{{ $a := repeat 300000000 "x" }}`,
		`{{ $l := list }}{{ range until 100000 }}{{ $l = append $l (repeat 100000 "x") }}{{ end }}`,
	} {
		req.Tree = chart(t, template)
		_, err := client.Render(t.Context(), req)
		expectLimit(t, err, render.LimitMemory)
	}

	req.Tree = chart(t, `{{ $a := repeat 50000000 "x" }}`)
	if _, err := client.Render(t.Context(), req); err != nil {
		t.Errorf("within the limit: %v", err)
	}
}

func TestARenderTheKernelKillsIsOverTheMemoryLimit(t *testing.T) {
	client := start(t)
	t.Chdir(write(t, t.TempDir(), map[string]string{misbehaviorFile: "killed"}))
	_, err := client.Render(t.Context(), request(t.TempDir(), v1alpha1.DeployPath{Path: ".", Tool: "Plain"}))
	expectLimit(t, err, render.LimitMemory)
}

func TestARenderLeavesNoProgramBehind(t *testing.T) {
	client := start(t)
	t.Chdir(write(t, t.TempDir(), map[string]string{misbehaviorFile: "leave a program behind"}))
	if _, err := client.Render(t.Context(), request(t.TempDir(), v1alpha1.DeployPath{Path: ".", Tool: "Plain"})); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); listening(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the program still runs")
		}
	}
}
