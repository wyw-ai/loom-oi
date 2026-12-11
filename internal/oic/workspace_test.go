package oic

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspaceRegistrationAndInFlightRootCheck(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "private-project")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	h, path, _ := newFixture(t, map[string]any{"fixture_role": "files", "root": root})
	if _, err := h.Load(path); err != nil {
		t.Fatal(err)
	}
	h.mu.RLock()
	registration := h.registrationLocked(nil)
	h.mu.RUnlock()
	wire, err := json.Marshal(registration)
	if err != nil || strings.Contains(string(wire), "private-project") {
		t.Fatalf("registration exposed local configuration: %v", err)
	}
	declared := registration.Apps[0].Workspace
	if declared == nil || len(declared.RootID) != 64 || declared.Role != "files" {
		t.Fatalf("wrong declaration %#v", declared)
	}
	invoke := func(id, digest, identity string) string {
		f := fixtureFrame(id, "echo")
		f.Context.AccessIdentity = "workspace:" + digest + ":" + identity
		reply := h.Invoke(context.Background(), f)
		if reply.Error != nil {
			return reply.Error.Code
		}
		return reply.Type
	}
	if invoke("valid", declared.RootID, "paired:abc:workbench") != "result" ||
		invoke("valid-env", declared.RootID, "consumer:workbench:TOKEN") != "result" ||
		invoke("other", strings.Repeat("0", 64), "paired:abc:workbench") != "WORKSPACE_MISMATCH" ||
		invoke("untrusted", declared.RootID, "anonymous:workbench") != "WORKSPACE_MISMATCH" ||
		invoke("wrong-service", declared.RootID, "consumer:other:TOKEN") != "WORKSPACE_MISMATCH" {
		t.Fatal("managed invocation did not enforce root and caller")
	}
	if err := os.Rename(root, filepath.Join(base, "previous")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	if invoke("replaced", declared.RootID, "paired:abc:workbench") != "WORKSPACE_MISMATCH" {
		t.Fatal("accepted a replaced directory")
	}
}

func TestWorkspaceRootsRolesAndOverrides(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	var cfg Config
	cfg.Host.ID, cfg.Channel.ID = "host", "channel"
	cfg.WorkspaceRoles = map[string]WorkspaceDeclaration{}
	cfg.AppConfig = map[string]map[string]any{
		"filesystem": {"root": root}, "shell": {"default_cwd": root}, "skills": {"workspace": root},
		"other": {"root": other}, "bash": {"default_cwd": root},
	}
	bind := func(code, role string) *workspaceBinding {
		a := &loadedApp{spec: &appSpec{}, workers: map[string]*worker{"root": {workspaceRole: role}}}
		a.spec.definition.App.Code = code
		return bindWorkspace(cfg, a)
	}
	files := bind("filesystem", "files")
	shell := bind("shell", "terminal")
	skills := bind("skills", "skills")
	if files == nil || shell == nil || skills == nil || files.role.RootID != shell.role.RootID ||
		shell.role.RootID != skills.role.RootID || files.role.RootID == bind("other", "files").role.RootID {
		t.Fatal("workspace was not scoped to the fixed root")
	}
	if bind("filesystem", "") != nil || bind("bash", "") != nil {
		t.Fatal("role guessed by name")
	}
	cfg.WorkspaceRoles["bash"] = WorkspaceDeclaration{Role: "terminal", Project: "project-one"}
	if b := bind("bash", ""); b == nil || b.role.Project != "project-one" || b.role.RootID != files.role.RootID {
		t.Fatal("explicit legacy role ignored")
	}
	cfg.WorkspaceRoles["filesystem"] = WorkspaceDeclaration{Disabled: true}
	cfg.WorkspaceRoles["shell"] = WorkspaceDeclaration{Role: "files"}
	cfg.AppConfig["skills"]["allowed_callers"] = []any{}
	if bind("filesystem", "files") != nil || bind("shell", "terminal") != nil || bind("skills", "skills") != nil {
		t.Fatal("disabled, conflicting or unauthorized instance promoted")
	}
	cfg.AppConfig["skills"]["allow_managed_workspaces"] = true
	if bind("skills", "skills") == nil {
		t.Fatal("explicit managed Skill grant ignored")
	}
	cfg.WorkspaceRoles["bash"] = WorkspaceDeclaration{Project: "../escape"}
	if validateWorkspaceRoles(cfg.WorkspaceRoles) == nil {
		t.Fatal("path accepted as a project identifier")
	}
}
