//go:build linux

package procgroup

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Each group has its own subreaper supervisor. Unlike a process-group-only
// kill, this also reclaims ordinary PTY children that create a new session.
// The supervisor is a re-exec of the importing binary and runs before main.
const supervisorEnv = "LOOM_OI_PROCESS_SUPERVISOR_V1"

// reapInterval backs SIGCHLD up: an orphan reparented after it died may arrive
// without a signal, and a multi-threaded orphan is not reapable until its last
// thread is released, after the signal has already fired. The slow tick
// collects both.
const reapInterval = time.Second

type launchSpec struct {
	Path       string
	Args       []string
	ExtraFiles int
}
type Group struct {
	mu      sync.Mutex
	process *os.Process
	closed  bool
}

func New() (*Group, error) { return &Group{}, nil }

// The supervisor owns a single worker. Look across all threads because
// a child may have been spawned by any OS thread, or adopted on exit.
func (g *Group) HasChildren() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed || g.process == nil {
		return false
	}
	children := func(pid string) ([]string, error) {
		root := "/proc/" + pid + "/task/"
		tasks, err := os.ReadDir(root)
		if err != nil {
			return nil, err
		}
		var out []string
		for _, thread := range tasks {
			data, err := os.ReadFile(root + thread.Name() + "/children")
			if err != nil {
				return nil, err
			}
			out = append(out, strings.Fields(string(data))...)
		}
		return out, nil
	}
	workers, err := children(strconv.Itoa(g.process.Pid))
	if err != nil || len(workers) != 1 {
		return true
	}
	procs, err := children(workers[0])
	return err != nil || len(procs) > 0
}

func (g *Group) Start(cmd *exec.Cmd) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed || g.process != nil {
		return errors.New("process group is not startable")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	ackRead, ackWrite, err := os.Pipe()
	if err != nil {
		return err
	}
	defer ackRead.Close()
	defer ackWrite.Close()
	spec, _ := json.Marshal(launchSpec{Path: cmd.Path, Args: cmd.Args, ExtraFiles: len(cmd.ExtraFiles)})
	cmd.ExtraFiles = append(cmd.ExtraFiles, ackWrite)
	env := cmd.Env
	if env == nil {
		env = os.Environ()
	}
	env = withoutSupervisor(env)
	cmd.Env = append(env, supervisorEnv+"="+base64.RawURLEncoding.EncodeToString(spec))
	cmd.Path = exe
	cmd.Args = []string{exe, "--loom-process-supervisor"}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	if !cmd.SysProcAttr.Setsid {
		cmd.SysProcAttr.Setpgid = true
	}
	cmd.SysProcAttr.Pdeathsig = syscall.SIGTERM
	if err = cmd.Start(); err != nil {
		return err
	}
	g.process = cmd.Process
	_ = ackWrite.Close()
	_ = ackRead.SetReadDeadline(time.Now().Add(10 * time.Second))
	var status [1]byte
	if _, err = io.ReadFull(ackRead, status[:]); err != nil || status[0] != 0 {
		message, _ := io.ReadAll(ackRead)
		_ = g.process.Signal(syscall.SIGTERM)
		_ = cmd.Wait()
		if len(message) > 0 {
			return fmt.Errorf("start target: %s", message)
		}
		return fmt.Errorf("target startup handshake failed: %w", err)
	}
	return nil
}

func (g *Group) Close() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return nil
	}
	g.closed = true
	if g.process == nil {
		return nil
	}
	err := g.process.Signal(syscall.SIGTERM)
	if errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

func withoutSupervisor(env []string) []string {
	out := make([]string, 0, len(env))
	for _, v := range env {
		if !strings.HasPrefix(v, supervisorEnv+"=") {
			out = append(out, v)
		}
	}
	return out
}

func init() {
	raw := os.Getenv(supervisorEnv)
	if raw == "" {
		return
	}
	if len(os.Args) != 2 || os.Args[1] != "--loom-process-supervisor" {
		return
	}
	encoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		os.Exit(125)
	}
	var spec launchSpec
	if json.Unmarshal(encoded, &spec) != nil || spec.Path == "" {
		os.Exit(125)
	}
	if unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) != nil {
		os.Exit(125)
	}
	// The parent-death signal may arrive before signal.Notify; check the parent
	// again after installing the handler to cover this startup window.
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, syscall.SIGTERM)
	// A terminal sends Ctrl+C/Ctrl+\ to the foreground process group, which
	// includes this supervisor. Catch (rather than SIG_IGN) these signals so
	// exec still gives the target its normal signal dispositions. The target
	// decides whether to stop; a terminal interrupt is not a management kill.
	terminalSignals := make(chan os.Signal, 1)
	signal.Notify(terminalSignals, syscall.SIGINT, syscall.SIGQUIT)
	// Orphaned descendants are adopted by this subreaper as soon as their own
	// parent exits, not only once the direct child exits. Reap them while the
	// worker lives: a browser that crashes or is killed leaves its process
	// tree behind, and every unreaped zombie keeps counting against the
	// container's pids limit until the worker stops. The registration precedes
	// Start so no early delivery is missed.
	adopted := make(chan os.Signal, 1)
	signal.Notify(adopted, syscall.SIGCHLD)
	if os.Getppid() == 1 {
		os.Exit(125)
	}
	child := exec.Command(spec.Path, spec.Args[1:]...)
	child.Args = spec.Args
	child.Env = withoutSupervisor(os.Environ())
	child.Stdin = os.Stdin
	child.Stdout = os.Stdout
	child.Stderr = os.Stderr
	ack := os.NewFile(uintptr(3+spec.ExtraFiles), "startup-status")
	syscall.CloseOnExec(int(ack.Fd()))
	for i := 0; i < spec.ExtraFiles; i++ {
		child.ExtraFiles = append(child.ExtraFiles, os.NewFile(uintptr(3+i), "inherited-file"))
	}
	if err := child.Start(); err != nil {
		_, _ = ack.Write(append([]byte{1}, []byte(err.Error())...))
		_ = ack.Close()
		os.Exit(126)
	}
	direct := child.Process.Pid
	go func() {
		ticker := time.NewTicker(reapInterval)
		defer ticker.Stop()
		for {
			select {
			case <-adopted:
			case <-ticker.C:
			}
			reapAdopted(direct)
		}
	}()
	_, _ = ack.Write([]byte{0})
	_ = ack.Close()
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	var waitErr error
	select {
	case waitErr = <-done:
	case <-signals:
		terminateDescendants(syscall.SIGTERM)
		select {
		case waitErr = <-done:
		case <-time.After(2 * time.Second):
			terminateDescendants(syscall.SIGKILL)
			waitErr = <-done
		}
	}
	// Once the direct child exits, orphaned descendants are adopted by this
	// private subreaper. Repeated enumeration closes fork/exit races.
	deadline := time.Now().Add(2 * time.Second)
	for {
		n := terminateDescendants(syscall.SIGKILL)
		reapChildren()
		if n == 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	code := 0
	var exitSignal syscall.Signal
	if waitErr != nil {
		code = 1
		if e, ok := waitErr.(*exec.ExitError); ok {
			code = e.ExitCode()
			if st, ok := e.Sys().(syscall.WaitStatus); ok && st.Signaled() {
				code = 128 + int(st.Signal())
				exitSignal = st.Signal()
			}
		}
	}
	if exitSignal != 0 {
		// Preserve signal termination for the owner's WaitStatus after all
		// descendants have been reaped, rather than masquerading as exit 143.
		signal.Reset(exitSignal)
		_ = syscall.Kill(os.Getpid(), exitSignal)
		time.Sleep(100 * time.Millisecond)
	}
	os.Exit(code)
}

func terminateDescendants(sig syscall.Signal) int {
	type entry struct{ pid, parent int }
	var all []entry
	dirs, _ := os.ReadDir("/proc")
	for _, d := range dirs {
		pid, e := strconv.Atoi(d.Name())
		if e != nil {
			continue
		}
		b, e := os.ReadFile("/proc/" + d.Name() + "/stat")
		if e != nil {
			continue
		}
		i := strings.LastIndexByte(string(b), ')')
		if i < 0 {
			continue
		}
		f := strings.Fields(string(b)[i+1:])
		if len(f) < 2 {
			continue
		}
		pp, _ := strconv.Atoi(f[1])
		all = append(all, entry{pid, pp})
	}
	owned := map[int]bool{os.Getpid(): true}
	changed := true
	for changed {
		changed = false
		for _, p := range all {
			if owned[p.parent] && !owned[p.pid] {
				owned[p.pid] = true
				changed = true
			}
		}
	}
	n := 0
	for _, p := range all {
		if p.pid != os.Getpid() && owned[p.pid] {
			_ = syscall.Kill(p.pid, sig)
			n++
		}
	}
	return n
}
func reapChildren() {
	for {
		var st syscall.WaitStatus
		pid, _ := syscall.Wait4(-1, &st, syscall.WNOHANG, nil)
		if pid <= 0 {
			return
		}
	}
}

// reapAdopted waits for zombies among the processes parented to this
// supervisor, excluding the direct worker whose exit status belongs to
// exec.Cmd.Wait. The supervisor's own children lists replace Wait4(-1), which
// would steal that status, and name every adopted zombie without walking
// each PID on the host. waitid targets the adopted PID explicitly; Wait4 may
// leave such zombies waitable even when they are parented by a subreaper.
// Signals coalesce, so each delivery rescans the whole set.
func reapAdopted(direct int) {
	self := os.Getpid()
	for _, pid := range supervisorChildren() {
		if pid == direct {
			continue
		}
		data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil {
			continue
		}
		i := strings.LastIndexByte(string(data), ')')
		if i < 0 {
			continue
		}
		fields := strings.Fields(string(data)[i+1:])
		if len(fields) < 2 || fields[0] != "Z" {
			continue
		}
		parent, _ := strconv.Atoi(fields[1])
		if parent != self {
			continue
		}
		_ = unix.Waitid(unix.P_PID, pid, nil, unix.WEXITED|unix.WNOHANG, nil)
	}
}

// supervisorChildren lists the processes whose parent is this process. A
// child is linked to the thread that forked it and an orphan to the thread
// that reparented it, so every thread's children file is read. The files need
// CONFIG_PROC_CHILDREN; without them orphans are reaped once the worker exits,
// as before. A thread that exited since the listing is skipped.
func supervisorChildren() []int {
	tasks, err := os.ReadDir("/proc/self/task")
	if err != nil {
		return nil
	}
	var pids []int
	for _, task := range tasks {
		data, err := os.ReadFile("/proc/self/task/" + task.Name() + "/children")
		if err != nil {
			continue
		}
		for _, field := range strings.Fields(string(data)) {
			if pid, err := strconv.Atoi(field); err == nil {
				pids = append(pids, pid)
			}
		}
	}
	return pids
}
