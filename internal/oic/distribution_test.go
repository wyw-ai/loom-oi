package oic

import (
	"os"
	"path/filepath"
	"testing"
)

// Reissuing a bundle after one independent app release must not force the
// unchanged member to adopt the bundle's version or replace shared content.
func TestMixedVersionBundleUpgrade(t *testing.T) {
	h, _ := newDeviceTest(t)
	dir := t.TempDir()
	member := func(name, version string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(dir, name), 0700); err != nil {
			t.Fatal(err)
		}
		app := fixtureDefinition(t)
		app.App.Code, app.App.Version = name, version
		writeYAML(t, filepath.Join(dir, name, "app.yaml"), app)
	}
	bundle := func(name, version string) {
		t.Helper()
		members := []map[string]string{{"path": "shared/app.yaml"}}
		if name == "tools" {
			members = append(members, map[string]string{"path": "editor/app.yaml"})
		}
		writeYAML(t, filepath.Join(dir, "bundle.yaml"), map[string]any{
			"version": 1, "bundle": map[string]string{"code": name, "version": version}, "packages": members,
		})
	}
	install := func() {
		t.Helper()
		plan := mustLocal(t, h, "plan_install", map[string]any{"source": dir})
		mustLocal(t, h, "install_app", map[string]any{"plan_id": plan["plan_id"]})
	}
	member("shared", "3.0.0")
	bundle("base", "5.0.0")
	install()
	member("editor", "1.0.0")
	bundle("tools", "7.0.0")
	install()
	shared := h.device.Packages["shared"]
	member("editor", "1.1.0")
	bundle("tools", "7.1.0")
	request := map[string]any{"name": "bundle:tools", "dry_run": true}
	plan := mustLocal(t, h, "upgrade_app", request)
	if plan["version"] != "7.1.0" || plan["worker_started"] != false || h.device.Packages["editor"].Version != "1.0.0" {
		t.Fatalf("unexpected preview or installation %v", plan)
	}
	mustLocal(t, h, "upgrade_app", map[string]any{"name": "bundle:tools"})
	if !samePackage(shared, h.device.Packages["shared"]) || h.device.Packages["editor"].Version != "1.1.0" ||
		h.device.Plans[h.device.BundlePlans["base"]].Version != "5.0.0" || len(h.packageReferences("shared")) != 2 {
		t.Fatal("bundle upgrade changed a shared member, dropped a reference, or lost a version pin")
	}
}

// Inspect a native distribution ZIP in an isolated OIC. Do not connect a
// device, start bundled executables or commit the plan.
func TestWorkspaceDistributionPreview(t *testing.T) {
	source, digest := os.Getenv("OIC_TEST_DISTRIBUTION_ARCHIVE"), os.Getenv("OIC_TEST_DISTRIBUTION_SHA256")
	if source == "" && digest == "" {
		t.Skip("set OIC_TEST_DISTRIBUTION_ARCHIVE and OIC_TEST_DISTRIBUTION_SHA256")
	}
	if !filepath.IsAbs(source) || filepath.Ext(source) != ".zip" || digest == "" {
		t.Fatal("expected absolute local ZIP path and a pinned SHA-256")
	}
	h, _ := newDeviceTest(t)
	result := mustLocal(t, h, "plan_install", map[string]any{
		"source": source, "sha256": digest, "inputs": map[string]any{"root": t.TempDir()},
	})
	plan := h.device.Plans[result["plan_id"].(string)]
	if plan.Bundle != "workspace" || plan.SHA256 != digest || len(plan.Packages) != 4 ||
		len(plan.Instances) != 1 || plan.Instances[0].Name != "workspace-manager" ||
		len(h.device.Packages) != 0 || len(h.device.Instances) != 0 {
		t.Fatal("unexpected Workspace Bundle preview")
	}
	versions := map[string]string{}
	for _, p := range plan.Packages {
		versions[p.Name] = p.Version
	}
	for _, name := range []string{"filesystem", "workspace", "shell", "skills"} {
		if versions[name] == "" {
			t.Fatalf("missing %s in %v", name, versions)
		}
	}
	t.Logf("Workspace Bundle %s sha256=%s members=%v", plan.Version, digest, versions)
}
