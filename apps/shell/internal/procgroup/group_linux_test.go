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
func processAlive(pid int) bool {
	b, e := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if e != nil {
		return false
	}
	i := strings.LastIndexByte(string(b), ')')
	if i < 0 {
		return false
	}
	parts := strings.Fields(string(b)[i+1:])
	return len(parts) > 0 && parts[0] != "Z"
}

func processParentAndState(pid int) (int, string) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, "gone"
	}
	i := strings.LastIndexByte(string(b), ')')
	if i < 0 {
		return 0, "invalid"
	}
	parts := strings.Fields(string(b)[i+1:])
	if len(parts) < 2 {
		return 0, "invalid"
	}
	parent, _ := strconv.Atoi(parts[1])
	return parent, parts[0]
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
	group, cmd, parent, middle, leaf := adoptedTree(t)
	if !group.HasChildren() {
		t.Fatal("live child process was not detected")
	}
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if processAlive(middle) {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		if _, err := os.Stat("/proc/" + strconv.Itoa(leaf)); os.IsNotExist(err) {
			if !processAlive(parent) {
				t.Fatalf("worker %d exited while waiting for the orphan to be reaped", parent)
			}
			if err = group.Close(); err != nil {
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
			return
		}
		if !processAlive(leaf) {
			t.Fatalf("orphan %d became an unreaped zombie", leaf)
		}
		time.Sleep(10 * time.Millisecond)
	}
	leafParent, leafState := processParentAndState(leaf)
	parentParent, parentState := processParentAndState(parent)
	middleParent, middleState := processParentAndState(middle)
	t.Fatalf("orphan %d was not reaped: leaf=%s/%d parent=%s/%d middle=%s/%d",
		leaf, leafState, leafParent, parentState, parentParent, middleState, middleParent)
}
