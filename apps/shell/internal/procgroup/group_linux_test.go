//go:build linux

package procgroup

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func prepareDetachedLeaf(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
func processState(pid int) string {
	b, e := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if e != nil {
		return ""
	}
	i := strings.LastIndexByte(string(b), ')')
	if i < 0 {
		return ""
	}
	parts := strings.Fields(string(b)[i+1:])
	if len(parts) == 0 {
		return ""
	}
	return parts[0]
}
func processAlive(pid int) bool {
	state := processState(pid)
	return state != "" && state != "Z"
}

func adoptedTree(t *testing.T) (*Group, *exec.Cmd, int, int, int) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "adopted")
	cmd := exec.Command(os.Args[0], "-test.run=^TestGroupHelper$", "--", "adopting-parent", path)
	cmd.Env = append(os.Environ(), "LOOM_GROUP_TEST_HELPER=1")
	group, err := New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { group.Close() })
	if err = group.Start(cmd); err != nil {
		t.Fatal(err)
	}
	parent := waitPID(t, path+".parent")
	middle := waitPID(t, path+".middle")
	leaf := waitPID(t, path+".leaf")
	if !processAlive(parent) {
		t.Fatalf("worker %d died during startup", parent)
	}
	assertLiveOrReaped(t, leaf)
	return group, cmd, parent, middle, leaf
}

func TestAdoptedDescendantsAreReapedWhileTheWorkerLives(t *testing.T) {
	group, cmd, parent, _, leaf := adoptedTree(t)
	if !group.HasChildren() {
		t.Fatal("live child process was not detected")
	}
	// The leaf dies before its parent, so the supervisor receives it as an
	// already dead orphan, possibly without a SIGCHLD, and collects it on its slow tick.
	// Only an orphan still present at the deadline is unreaped.
	deadline := time.Now().Add(5 * reapInterval)
	for processState(leaf) != "" {
		time.Sleep(10 * time.Millisecond)
		if !processAlive(parent) {
			t.Fatalf("worker %d exited while waiting for the orphan to be reaped", parent)
		}
		if time.Now().After(deadline) {
			t.Fatalf("orphan %d was not reaped", leaf)
		}
	}
	if err := group.Close(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("group close timed out")
	}
	assertDead(t, parent)
}

func TestReapAdoptedWaitsOnlyForZombieChildren(t *testing.T) {
	start := func(mode string) *exec.Cmd {
		t.Helper()
		cmd := exec.Command(os.Args[0], "-test.run=^TestGroupHelper$", "--", mode, filepath.Join(t.TempDir(), mode))
		cmd.Env = append(os.Environ(), "LOOM_GROUP_TEST_HELPER=1")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		return cmd
	}
	exiting, living := start("exiting"), start("living")
	defer func() {
		_ = living.Process.Kill()
		_, _ = living.Process.Wait()
		_, _ = exiting.Process.Wait()
	}()
	deadline := time.Now().Add(5 * time.Second)
	for processState(exiting.Process.Pid) != "Z" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if processState(exiting.Process.Pid) != "Z" {
		t.Fatalf("child %d did not exit", exiting.Process.Pid)
	}
	children := map[int]bool{}
	for _, pid := range supervisorChildren() {
		children[pid] = true
	}
	if !children[exiting.Process.Pid] || !children[living.Process.Pid] {
		t.Fatalf("own children not listed: %v", children)
	}
	// The excluded PID keeps its status for exec.Cmd.Wait; a live child is
	// left alone even when another child is reaped.
	reapAdopted(exiting.Process.Pid)
	if processState(exiting.Process.Pid) != "Z" {
		t.Fatal("excluded child was reaped")
	}
	// A multi-threaded child's leader is reported as a zombie before its last
	// thread is released, and until then a non-blocking wait returns without
	// reaping it. Collect it as the supervisor's tick does: retry until the
	// deadline and fail only if it is still there.
	deadline = time.Now().Add(5 * time.Second)
	for processState(exiting.Process.Pid) != "" && time.Now().Before(deadline) {
		reapAdopted(living.Process.Pid)
		time.Sleep(10 * time.Millisecond)
	}
	if state := processState(exiting.Process.Pid); state != "" {
		t.Fatalf("zombie child %d was not reaped: state=%s", exiting.Process.Pid, state)
	}
	if !processAlive(living.Process.Pid) {
		t.Fatal("live child was reaped")
	}
}
