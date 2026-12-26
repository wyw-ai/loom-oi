package oic

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestPoolRollout(t *testing.T) {
	type obj = map[string]any
	h, cfg := newDeviceTest(t)
	const id = "web-test"
	artifact := func(version string, broken bool) string {
		d := fixtureDefinition(t)
		d.App.Version = version
		d.Exports = &protocol.AppExports{Name: "sample", Actions: []string{"echo"}}
		if broken {
			d.Runtime = map[string]any{"command": []any{"go", "version"}}
		}
		source := filepath.Join(t.TempDir(), "app.yaml")
		writeYAML(t, source, d)
		return source
	}
	v1, v2, bad := artifact("1", false), artifact("2", false), artifact("3", true)
	plan := mustLocal(t, h, "plan_install", obj{"source": v1, "instance": obj{"name": id}})
	mustLocal(t, h, "install_app", obj{"plan_id": plan["plan_id"]})
	policy := obj{"replicas": 3, "max_surge": 1, "max_unavailable": 0, "min_ready_seconds": 0, "drain_timeout": 2}
	prepare := func(source string) obj {
		t.Helper()
		in := obj{"instance_id": id, "source": source, "policy": policy, "dry_run": true}
		res := mustLocal(t, h, "rollout_instance", in)
		in["sha256"], in["dry_run"], in["expected_revision"] = res["sha256"], false, res["previous_revision"]
		if res["revision"] == "" || res["host"] != "windows-a" || res["channel"] != "channel-a" || res["exports_compatible"] != true || res["instance_exports"] == nil {
			t.Fatal("incomplete receipt", res)
		}
		return in
	}
	run := func(source string) {
		t.Helper()
		res := mustLocal(t, h, "rollout_instance", prepare(source))
		if int(res["ready_replicas"].(float64)) != policy["replicas"] {
			t.Fatalf("not ready: %+v", res)
		}
	}
	invoke := func(h *Host) protocol.Frame {
		return h.Invoke(t.Context(), protocol.Frame{App: id, Action: "echo", Input: obj{}, CallID: protocol.ID("test-"), Context: protocol.Context{AccessIdentity: "local", InstanceRef: "local"}})
	}
	pids := func(h *Host, count int) map[string]bool {
		t.Helper()
		set := map[string]bool{}
		for range count {
			f := invoke(h)
			if f.Error != nil {
				t.Fatalf("invoke: %v", f.Error)
			}
			set[fmt.Sprint(resultMap(t, f)["pid"])] = true
		}
		if len(set) != count {
			t.Fatalf("expected %d workers, got %v", count, set)
		}
		return set
	}
	before := hashValue(h.device)
	in := prepare(v1)
	in["sha256"] = hashValue("not-approved")
	if _, err := h.LocalManage(t.Context(), "rollout_instance", in); err == nil || hashValue(h.device) != before {
		t.Fatal("dry-run or incorrect approval changed state")
	}
	stale := prepare(v1)
	run(v1)
	if _, err := h.LocalManage(t.Context(), "rollout_instance", stale); err == nil {
		t.Fatal("stale approval accepted")
	}
	first := pids(h, 3)
	rev := h.device.Instances[id].Revision
	run(v1)
	if h.device.Instances[id].Revision != rev || hashValue(pids(h, 3)) != hashValue(first) {
		t.Fatal("identical request restarted healthy replicas")
	}
	before = hashValue(h.device)
	if _, err := h.LocalManage(t.Context(), "rollout_instance", prepare(bad)); err == nil || hashValue(h.device) != before || hashValue(pids(h, 3)) != hashValue(first) {
		t.Fatal("broken candidate displaced healthy workers")
	}
	h.mu.RLock()
	victim := h.apps[id].pool.members[0].group.workers["root"]
	h.mu.RUnlock()
	if err := victim.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-victim.done:
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not exit")
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if f := invoke(h); f.Error != nil {
			t.Fatal(f.Error)
		}
		h.mu.RLock()
		ready := h.apps[id].pool.ready()
		h.mu.RUnlock()
		if ready == 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("worker was not replaced")
		}
		time.Sleep(10 * time.Millisecond)
	}
	old := pids(h, 3)
	in = prepare(v2)
	done := make(chan error, 1)
	go func() { _, err := h.LocalManage(t.Context(), "rollout_instance", in); done <- err }()
	probes := 0
polling:
	for {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			break polling
		default:
			if f := invoke(h); f.Error != nil {
				t.Fatal(f.Error)
			}
			probes++
			time.Sleep(time.Millisecond)
		}
	}
	for pid := range pids(h, 3) {
		if old[pid] {
			t.Fatal("old PID after rollout", pid)
		}
	}
	t.Logf("%d probes with no failure, original PIDs %v, new %v", probes, old, pids(h, 3))
	if h.device.Packages["fixture"].Source != v2 || h.device.Instances[id].Revision == rev {
		t.Fatal("incorrect revision committed")
	}
	// Hold the second worker after the first has already been replaced.
	// The drain timeout must roll the partial update back without killing
	// or re-dispatching that call.
	h.mu.RLock()
	pinned := h.apps[id].pool.members[1].group.workers["root"]
	h.mu.RUnlock()
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), workerPin{}, pinned))
	defer cancel()
	pending := make(chan protocol.Frame, 1)
	go func() {
		pending <- h.Invoke(ctx, protocol.Frame{App: id, Action: "wait", CallID: "pending", Input: obj{}, Context: protocol.Context{AccessIdentity: "local", InstanceRef: "local"}})
	}()
	for end := time.Now().Add(2 * time.Second); ; time.Sleep(time.Millisecond) {
		h.mu.RLock()
		called := h.calls["pending"] != nil
		h.mu.RUnlock()
		if called {
			break
		}
		if time.Now().After(end) {
			t.Fatal("call not pinned")
		}
	}
	policy["drain_timeout"] = 1
	before = hashValue(h.device)
	if _, err := h.LocalManage(t.Context(), "rollout_instance", prepare(v1)); err == nil || hashValue(h.device) != before {
		t.Fatal("timed out drain was committed")
	}
	h.mu.RLock()
	for _, m := range h.apps[id].pool.members {
		if m.tree != h.device.Packages["fixture"].Tree || !m.ready() {
			t.Error("incomplete rollback")
		}
	}
	h.mu.RUnlock()
	select {
	case f := <-pending:
		t.Fatal("in-flight request was interrupted", f.Error)
	default:
	}
	cancel()
	if f := <-pending; f.Error == nil || f.Error.Code != "CALL_CANCELLED" {
		t.Fatal("call did not survive until explicit cancellation", f.Error)
	}
	pids(h, 3)
	if err := h.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	restarted := restoredHost(t, cfg)
	beforeRestart := pids(restarted, 3)
	h = restarted
	policy["restart_id"] = "same-artifact-01"
	run(v2)
	newPIDs := pids(h, 3)
	if hashValue(beforeRestart) == hashValue(newPIDs) {
		t.Fatal("restart ID did not rotate workers")
	}
	run(v2)
	if hashValue(pids(h, 3)) != hashValue(newPIDs) {
		t.Fatal("replayed restart rotated workers twice")
	}
	delete(policy, "restart_id")
	policy["replicas"] = 5
	run(v2)
	expanded := pids(h, 5)
	for pid := range newPIDs {
		if !expanded[pid] {
			t.Fatal("scale out unexpectedly replaced a healthy worker")
		}
	}
	policy["replicas"], policy["max_surge"], policy["max_unavailable"] = 2, 0, 1
	run(v1)
	pids(h, 2)
}
