//go:build windows

// Package procgroup starts and reclaims an owned process tree. It is independent
// of application protocols and shell command semantics.
package procgroup

import (
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

type Group struct {
	mu     sync.Mutex
	job    windows.Handle
	root   uintptr
	closed bool
}

func New() (*Group, error) {
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err = windows.SetInformationJobObject(h, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	return &Group{job: h}, nil
}

// A worker and all its children are members of one private job. Only the
// worker itself should remain when a package is replaced.
func (g *Group) HasChildren() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return false
	}
	var list struct {
		Assigned, Count uint32
		PIDs            [2]uintptr
	}
	err := windows.QueryInformationJobObject(g.job, windows.JobObjectBasicProcessIdList, uintptr(unsafe.Pointer(&list)), uint32(unsafe.Sizeof(list)), nil)
	if err != nil || list.Assigned != list.Count || list.Count > 2 {
		return true
	}
	if list.Count < 2 {
		return list.Count == 1 && list.PIDs[0] != g.root
	}
	// A detached Windows daemon gets a system console host for each worker.
	// Ignore only this one helper, never arbitrary similarly named programs.
	if list.PIDs[1] == g.root {
		list.PIDs[0], list.PIDs[1] = list.PIDs[1], list.PIDs[0]
	}
	if list.PIDs[0] != g.root {
		return true
	}
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return true
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(list.PIDs[1]))
	if err != nil {
		return true
	}
	defer windows.CloseHandle(h)
	var image [windows.MAX_PATH]uint16
	n := uint32(len(image))
	err = windows.QueryFullProcessImageName(h, 0, &image[0], &n)
	return err != nil || !strings.EqualFold(windows.UTF16ToString(image[:]), filepath.Join(dir, "conhost.exe"))
}

// AddProcess attaches a suspended process before any user code can run. It is
// also used by the ConPTY adapter, which creates its own STARTUPINFOEX.
func (g *Group) AddProcess(pid int) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return errors.New("process group is closed")
	}
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	if err := windows.AssignProcessToJobObject(g.job, h); err != nil {
		return err
	}
	if g.root == 0 {
		g.root = uintptr(pid)
	}
	return nil
}

func (g *Group) Start(cmd *exec.Cmd) error {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED
	cmd.SysProcAttr.HideWindow = true
	if err := cmd.Start(); err != nil {
		return err
	}
	if err := g.AddProcess(cmd.Process.Pid); err != nil {
		cmd.Process.Kill()
		cmd.Wait()
		return err
	}
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err == nil {
		defer windows.CloseHandle(snapshot)
		entry := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
		err = windows.Thread32First(snapshot, &entry)
		for err == nil {
			if entry.OwnerProcessID == uint32(cmd.Process.Pid) {
				var thread windows.Handle
				thread, err = windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
				if err == nil {
					_, err = windows.ResumeThread(thread)
					windows.CloseHandle(thread)
				}
				if err == nil {
					return nil
				}
				break
			}
			err = windows.Thread32Next(snapshot, &entry)
		}
	}
	cmd.Process.Kill()
	cmd.Wait()
	if err == nil {
		err = errors.New("suspended process thread not found")
	}
	return err
}

func (g *Group) Close() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return nil
	}
	g.closed = true
	err := windows.TerminateJobObject(g.job, 1)
	closeErr := windows.CloseHandle(g.job)
	if err != nil {
		return err
	}
	return closeErr
}
