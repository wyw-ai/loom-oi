//go:build darwin

package procgroup

import (
	"errors"
	"os/exec"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

// Darwin does not provide Linux's subreaper. Own a separate process group;
// a PTY command already creates a session with the same process-group ID.
type Group struct {
	mu     sync.Mutex
	pid    int
	closed bool
}

func New() (*Group, error) { return &Group{}, nil }

func (g *Group) HasChildren() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed || g.pid == 0 {
		return false
	}
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return true
	}
	for _, p := range procs {
		if int(p.Eproc.Ppid) == g.pid || int(p.Eproc.Pgid) == g.pid && int(p.Proc.P_pid) != g.pid {
			return true
		}
	}
	return false
}

func (g *Group) Start(cmd *exec.Cmd) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed || g.pid != 0 {
		return errors.New("process group is not startable")
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	if !cmd.SysProcAttr.Setsid {
		cmd.SysProcAttr.Setpgid = true
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	g.pid = cmd.Process.Pid
	return nil
}

func (g *Group) Close() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return nil
	}
	g.closed = true
	if g.pid == 0 {
		return nil
	}
	err := syscall.Kill(-g.pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}
