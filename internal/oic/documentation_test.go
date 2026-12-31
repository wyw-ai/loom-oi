package oic

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wyw-ai/loom-oi/internal/appdocs"
	"github.com/wyw-ai/loom-oi/internal/protocol"
	"gopkg.in/yaml.v3"
)

func docsFixture(t *testing.T, path string) (AppDefinition, string) {
	t.Helper()
	d := fixtureDefinition(t)
	d.Docs = &appdocs.Manifest{Index: "docs/index.yaml"}
	d.Exports = &protocol.AppExports{Actions: []string{"echo"}}
	writeYAML(t, path, d)
	dir := filepath.Join(filepath.Dir(path), "docs")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	index := `title: User guide
documents:
  - {id: echo, title: Example, file: example.md, actions: [echo]}
  - {id: wait, title: Wait, file: wait.txt, actions: [echo, wait]}
`
	for name, text := range map[string]string{"index.yaml": index, "example.md": "Original body", "wait.txt": "Restricted body"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return d, filepath.Join(dir, "example.md")
}

func TestDocumentationReload(t *testing.T) {
	h, path, _ := newFixture(t, nil)
	d, body := docsFixture(t, path)
	if _, err := h.Load(path); err != nil {
		t.Fatal(err)
	}
	original := registeredApps(h)["fixture"]
	if original.Documentation == nil || original.Documentation.Documents[0].Text != "Original body" ||
		len(original.Actions) != len(d.Actions) || original.Metadata != nil || !slices.Equal(original.Exports.Actions, []string{"echo"}) {
		t.Fatalf("unexpected registration: %+v", original)
	}
	if result := h.Invoke(t.Context(), fixtureFrame("docs", "docs")); result.Error == nil {
		t.Fatal("static documentation added a worker action")
	}
	if err := os.WriteFile(body, []byte("New body"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Load(path); err == nil {
		t.Fatal("changed document considered identical")
	}
	if _, err := h.reload("fixture"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(body); err != nil {
		t.Fatal(err)
	}
	if _, err := h.reload("fixture"); err == nil {
		t.Fatal("accepted a missing document")
	}
	if registeredApps(h)["fixture"].Documentation.Documents[0].Text != "New body" || original.Documentation.Documents[0].Text != "Original body" {
		t.Fatal("reload lost the last valid snapshot")
	}
}

func TestDocumentationRequiresExplicitDeclaredActions(t *testing.T) {
	h, path, _ := newFixture(t, nil)
	d, _ := docsFixture(t, path)
	d.Docs.Action = "docs"
	writeYAML(t, path, d)
	if _, err := h.Load(path); err == nil {
		t.Fatal("declared a dynamic source without a docs action")
	}
	action := d.Actions["echo"]
	action.Handler = "echo"
	d.Actions["docs"] = action
	delete(d.Actions, "wait")
	writeYAML(t, path, d)
	if _, err := h.Load(path); err == nil {
		t.Fatal("accepted an undeclared visibility action")
	}
	d.Docs.Index = ""
	writeYAML(t, path, d)
	if _, err := h.Load(path); err != nil {
		t.Fatal(err)
	}
	app := registeredApps(h)["fixture"]
	if app.Documentation.Action != "docs" || len(app.Documentation.Documents) != 0 || !slices.Equal(app.Exports.Actions, []string{"echo"}) {
		t.Fatalf("unexpected dynamic registration: %+v", app)
	}
}

func TestInstalledDocumentation(t *testing.T) {
	h, cfg := newDeviceTest(t)
	d := fixtureDefinition(t)
	d.Docs = &appdocs.Manifest{Index: "docs/index.yaml"}
	raw, err := yaml.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	archive, _ := packageZip(t, map[string][]byte{
		"release/app.yaml":        raw,
		"release/docs/index.yaml": []byte("documents: [{id: usage, title: Usage, file: example.md}]"),
		"release/docs/example.md": []byte("Installed manual"),
	})
	src := filepath.Join(t.TempDir(), "example.zip")
	if err := os.WriteFile(src, archive, 0600); err != nil {
		t.Fatal(err)
	}
	p := mustLocal(t, h, "plan_install", map[string]any{"source": src, "instance": map[string]any{"name": "demo"}})
	receipt := mustLocal(t, h, "install_app", map[string]any{"plan_id": p["plan_id"]})
	for _, view := range []any{p, receipt, h.Apps(), h.device} {
		if data, err := json.Marshal(view); err != nil || strings.Contains(string(data), "Installed manual") {
			t.Fatal("management records should not contain documentation text", err)
		}
	}
	if err := h.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	h = restoredHost(t, cfg)
	app := registeredApps(h)["demo"]
	if app.Package != "fixture" || app.Documentation == nil || app.Documentation.Documents[0].Text != "Installed manual" {
		t.Fatalf("installed documentation not restored: %+v", app)
	}
}

func TestDocumentationRolloutChecksEncodedRegistration(t *testing.T) {
	h, _ := newDeviceTest(t)
	source := filepath.Join(t.TempDir(), "app.yaml")
	_, body := docsFixture(t, source)
	plan := mustLocal(t, h, "plan_install", map[string]any{"source": source, "instance": map[string]any{"name": "demo"}})
	mustLocal(t, h, "install_app", map[string]any{"plan_id": plan["plan_id"]})
	// All documents fit the per-package byte limits, but JSON escapes each
	// less-than sign and the complete registration exceeds one MiB.
	if err := os.WriteFile(body, []byte(strings.Repeat("<", 64<<10)), 0600); err != nil {
		t.Fatal(err)
	}
	index := "documents:\n"
	for _, id := range []string{"a", "b", "c"} {
		index += "  - {id: " + id + ", title: Guide, file: example.md}\n"
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(body), "index.yaml"), []byte(index), 0600); err != nil {
		t.Fatal(err)
	}
	in := map[string]any{"instance_id": "demo", "source": source, "dry_run": true,
		"policy": map[string]any{"replicas": 1, "max_surge": 1, "drain_timeout": 2}}
	preview := mustLocal(t, h, "rollout_instance", in)
	in["sha256"], in["dry_run"] = preview["sha256"], false
	if _, err := h.LocalManage(t.Context(), "rollout_instance", in); err == nil || !strings.Contains(err.Error(), "frame") {
		t.Fatalf("expected oversized registration error, got %v", err)
	}
	app := registeredApps(h)["demo"]
	if !app.Ready || app.Documentation.Documents[0].Text != "Original body" || h.device.Instances["demo"].Revision != preview["previous_revision"] {
		t.Fatal("failed rollout displaced the approved package")
	}
}

func TestWorkspaceDocumentationRespectsSelectedActions(t *testing.T) {
	h, path, _ := newFixture(t, nil)
	d, _ := docsFixture(t, path)
	d.Workspace = &WorkspacePackage{RootField: "project", Actions: []string{"echo"}}
	d.Actions["docs"] = d.Actions["echo"]
	d.Docs.Action = "docs"
	writeYAML(t, path, d)
	spec, err := readApp(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := workspaceRuntime{h: h}
	if _, err := r.checkPackage("fixture", spec); err != nil {
		t.Fatal(err)
	}
	docs := spec.documentation
	if docs.Action != "" || len(docs.Documents) != 1 || docs.Documents[0].ID != "echo" {
		t.Fatalf("retained docs for unavailable actions: %+v", docs)
	}
}
