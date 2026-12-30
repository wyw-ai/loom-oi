package oic

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestIdleUpdatesPreserveContractAndFullMemberSet(t *testing.T) {
	h, _ := newDeviceTest(t)
	r := &RegistryOrigin{Kind: "bundle", Publisher: "official", Package: "tools"}
	member := func(name, version, field string) devicePackage {
		return devicePackage{Name: name, Owner: "local", Registry: r, Actions: []string{"list"}, Contracts: map[string]any{"workspace": map[string]any{"version": version, "root_field": field, "actions": []string{"list"}}}}
	}
	h.device.Bundles["tools"] = []string{"reader"}
	h.device.Packages["reader"] = member("reader", "1", "root")
	h.device.Packages["retained"] = member("retained", "1", "root")
	p := installPlan{Actor: "local", Bundle: "tools", Registry: r, Packages: []devicePackage{member("reader", "2", "root")}}
	if err := h.checkIdlePlan(p); err != nil {
		t.Fatal(err)
	}
	actionChange, exportChange := p.Packages[0], p.Packages[0]
	actionChange.Actions = []string{"list", "write"}
	exportChange.Exports = &protocol.AppExports{Name: "new", Actions: []string{"list"}}
	for _, candidate := range []devicePackage{member("retained", "2", "root"), member("reader", "2", "other"), actionChange, exportChange} {
		p.Packages[0] = candidate
		if h.checkIdlePlan(p) == nil {
			t.Fatal("idle update widened the installation", candidate)
		}
	}
}

func TestRecoveryNeedsWorkerAndOriginalPublication(t *testing.T) {
	h, _ := newDeviceTest(t)
	manager := &loadedApp{instanceID: "manager", spec: &appSpec{}, publishedIDs: map[string]string{"project": "manager"}, publications: map[string]protocol.Publication{"project": {Members: []protocol.PublishedMember{{App: "child", Action: "read"}}}}}
	child := &loadedApp{instanceID: "child", delegatedBy: "manager", spec: &appSpec{}}
	h.apps["manager"], h.apps["child"] = manager, child
	checks := h.recoveryChecksLocked(t.Context(), []string{"manager"})
	if len(checks) != 1 {
		t.Fatal("missing child")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	delete(h.apps, "child")
	if h.observeRecovery(ctx, checks)["status"] != "pending" {
		t.Fatal("manager alone was considered ready")
	}
	h.apps["child"] = child
	delete(manager.publishedIDs, "project")
	if h.observeRecovery(ctx, checks)["status"] != "pending" {
		t.Fatal("unpublished project was considered ready")
	}
	manager.publishedIDs["project"] = "manager"
	if h.observeRecovery(ctx, checks)["status"] != "ready" {
		t.Fatal("restored project not recognized")
	}
}

func TestUpgradeDefersWhileInstanceHasActiveCall(t *testing.T) {
	h, _ := newDeviceTest(t)
	app := fixtureDefinition(t)
	app.App.Version = "1.0.0"
	path := filepath.Join(t.TempDir(), "app.yaml")
	writeYAML(t, path, app)
	plan := mustLocal(t, h, "plan_install", map[string]any{"source": path, "instance": map[string]any{"name": "live"}})
	mustLocal(t, h, "install_app", map[string]any{"plan_id": plan["plan_id"]})
	app.App.Version = "1.1.0"
	writeYAML(t, path, app)
	f := fixtureFrame(protocol.ID("call_"), "wait")
	f.App = "live"
	done := make(chan protocol.Frame, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { done <- h.Invoke(ctx, f) }()
	eventually(t, func() bool {
		h.mu.RLock()
		defer h.mu.RUnlock()
		r := h.calls[f.CallID]
		return r != nil && r.finished.IsZero()
	})
	state := hashValue(h.device)
	preview := mustLocal(t, h, "upgrade_app", map[string]any{"name": "fixture", "dry_run": true})
	if busy := preview["busy"].([]any); len(busy) != 1 || busy[0] != "live" {
		t.Fatal(preview)
	}
	if _, err := h.LocalManage(ctx, "upgrade_app", map[string]any{"name": "fixture", "restart": true, "sha256": preview["sha256"]}); !errors.Is(err, errUpgradeBusy) || hashValue(h.device) != state {
		t.Fatal("upgrade crossed a live request or changed installation", err)
	}
	select {
	case <-done:
		t.Fatal("management interrupted the request")
	default:
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("fixture did not acknowledge cancellation")
	}
	if result := mustLocal(t, h, "upgrade_app", map[string]any{"name": "fixture", "restart": true, "sha256": preview["sha256"]}); result["version"] != "1.1.0" {
		t.Fatal(result)
	}
}

func TestPolicyAndSuppressionSurviveRestart(t *testing.T) {
	h, path := newDeviceTest(t)
	pkg := devicePackage{Name: "editor", Version: "1.2.3", SHA256: strings.Repeat("a", 64), Owner: "local", Registry: &RegistryOrigin{Name: "registry", Publisher: "publisher", Kind: "app", Package: "editor"}}
	if err := h.change(func(d *deviceState) { d.Packages[pkg.Name] = pkg }); err != nil {
		t.Fatal(err)
	}
	if got := mustLocal(t, h, "list_apps", nil)["apps"].([]any)[0].(map[string]any)["update"].(map[string]any); got["status"] != "unchecked" || got["policy"] != "notify" {
		t.Fatal(got)
	}
	for _, in := range []map[string]any{{"name": "editor", "policy": "always"}, {"name": "editor", "policy": "idle"}, {"name": "editor", "policy": "notify", "dry_run": true}} {
		if _, err := h.LocalManage(t.Context(), "upgrade_app", in); err == nil {
			t.Fatal(in)
		}
	}
	mustLocal(t, h, "upgrade_app", map[string]any{"name": "editor", "policy": "manual"})
	if err := h.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	h = restoredHost(t, path)
	h.pollUpdate("editor")
	if u := h.device.updateFor("editor"); u.Status != "unchecked" || u.Policy != "manual" || u.CheckedAt != "" {
		t.Fatal(u)
	}
	mustLocal(t, h, "list_apps", map[string]any{"name": "editor", "check_updates": true})
	if u := h.device.updateFor("editor"); u.Status != "unavailable" || u.CheckedAt == "" || u.Latest != nil {
		t.Fatal(u)
	}
	next := strings.Repeat("b", 64)
	u := packageUpdate{Held: next, HoldReason: "automatic_upgrade_failed"}
	for _, c := range []struct{ version, digest, status string }{
		{"1.2.3", pkg.SHA256, "current"},
		{"1.2.3", next, "blocked"},
		{"1.0.0", next, "blocked"},
		{"1.3.0", next, "failed"},
		{"2.0.0", strings.Repeat("c", 64), "available"},
	} {
		u.compare(pkg, map[string]any{"version": c.version, "sha256": c.digest}, nil)
		if c.status != u.Status {
			t.Fatalf("%#v: got %#v", c, u)
		}
	}
}

func TestIdleFencesDelegatedChildrenAndOutstandingLeases(t *testing.T) {
	h, _ := newDeviceTest(t)
	w := &worker{}
	a := &loadedApp{delegatedBy: "manager", workers: map[string]*worker{"root": w}}
	h.apps["child"] = a
	names := []string{"manager"}
	h.calls["request"] = &callRecord{app: a, finished: time.Now()}
	if len(h.busyLocked(names, false)) != 0 || len(h.busyLocked(names, true)) != 1 {
		t.Fatal("manual and automatic quiet windows not respected")
	}
	delete(h.calls, "request")
	h.peers["p"] = &connection{executions: executionStore{ops: map[string]*localExecution{"op": {device: w}}}}
	if len(h.busyLocked(names, false)) != 1 {
		t.Fatal("active operation disappeared")
	}
	delete(h.peers, "p")
	delete(h.apps, "child")
}
