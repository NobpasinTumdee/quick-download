package procjob

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestChildDiesWithParent runs this test binary as a "parent" that joins the
// job and starts a long-lived "grandchild", then kills the parent outright -
// the way Task Manager or a crash would. The grandchild must die with it.
func TestChildDiesWithParent(t *testing.T) {
	switch os.Getenv("PROCJOB_ROLE") {
	case "parent":
		if err := KillChildrenWithMe(); err != nil {
			os.Stderr.WriteString(err.Error())
			os.Exit(3)
		}
		child := exec.Command(os.Args[0], "-test.run=TestChildDiesWithParent")
		child.Env = append(os.Environ(), "PROCJOB_ROLE=grandchild")
		if err := child.Start(); err != nil {
			os.Exit(4)
		}
		_ = os.WriteFile(os.Getenv("PROCJOB_PIDFILE"), []byte(strconv.Itoa(child.Process.Pid)), 0o644)
		time.Sleep(time.Minute)
		os.Exit(0)
	case "grandchild":
		time.Sleep(time.Minute)
		os.Exit(0)
	}

	pidFile := filepath.Join(t.TempDir(), "pid")
	parent := exec.Command(os.Args[0], "-test.run=TestChildDiesWithParent")
	parent.Env = append(os.Environ(), "PROCJOB_ROLE=parent", "PROCJOB_PIDFILE="+pidFile)
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}

	var pid int
	deadline := time.Now().Add(15 * time.Second)
	for pid == 0 {
		if time.Now().After(deadline) {
			_ = parent.Process.Kill()
			t.Fatal("parent never started its child")
		}
		if raw, err := os.ReadFile(pidFile); err == nil && len(raw) > 0 {
			pid, _ = strconv.Atoi(string(raw))
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !alive(pid) {
		t.Fatal("grandchild not running before the kill")
	}

	_ = parent.Process.Kill() // TerminateProcess: no cleanup code runs
	_ = parent.Wait()

	deadline = time.Now().Add(5 * time.Second)
	for alive(pid) {
		if time.Now().After(deadline) {
			_ = exec.Command("taskkill", "/F", "/PID", strconv.Itoa(pid)).Run()
			t.Fatal("grandchild outlived its killed parent")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func alive(pid int) bool {
	out, _ := exec.Command("tasklist", "/FI", "PID eq "+strconv.Itoa(pid), "/NH").Output()
	return strings.Contains(string(out), strconv.Itoa(pid))
}
