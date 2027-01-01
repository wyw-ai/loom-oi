package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestVersionChecksClientCommitWithoutRunningService(t *testing.T) {
	oldCommit, oldCore := buildCommit, coreCommit
	defer func() { buildCommit, coreCommit = oldCommit, oldCore }()
	buildCommit, coreCommit = "client-revision", "core-revision"
	var out bytes.Buffer
	if err := run([]string{"--json", "version"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	var info map[string]any
	if err := json.Unmarshal(out.Bytes(), &info); err != nil || info["commit"] != buildCommit ||
		info["loom-core"] != coreCommit || info["oic"] != "ci-"+buildCommit || info["protocol"] == nil {
		t.Fatalf("wrong client metadata: %s (%v)", out.String(), err)
	}
}

func TestLoginHookIsolated(t *testing.T) {
	root := t.TempDir()
	t.Setenv("APPDATA", root)
	t.Setenv("XDG_CONFIG_HOME", root)
	t.Setenv("HOME", root)
	cfg := filepath.Join(root, "config with spaces.yaml")
	if e := os.WriteFile(cfg, []byte("version: 1\n"), 0600); e != nil {
		t.Fatal(e)
	}
	for _, platform := range []string{"windows", "linux", "darwin"} {
		_, body, e := loginEntry(platform, root, root, filepath.Join(root, "Loom OIC"), cfg)
		if e != nil || !bytes.Contains(body, []byte("config with spaces")) {
			t.Fatal(platform, e)
		}
		if _, _, e = loginEntry(platform, root, root, "oic", "config\nrun"); e == nil {
			t.Fatal(platform)
		}
	}
	if runtime.GOOS != "windows" && runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("unsupported platform")
	}
	path, _, e := loginEntry(runtime.GOOS, root, root, "oic", cfg)
	if e != nil {
		t.Fatal(e)
	}
	for _, op := range []string{"enable", "enable", "disable", "disable"} {
		var out bytes.Buffer
		if e := run([]string{"autostart", op, "--config", cfg}, &out, &out); e != nil {
			t.Fatal(op, e)
		}
		_, e := os.Stat(path)
		if op == "enable" && e != nil || op == "disable" && !os.IsNotExist(e) {
			t.Fatal(op, e)
		}
	}
	if _, e := os.Stat(cfg); e != nil {
		t.Fatal("config should remain after disabling")
	}
}
func TestUnsupportedFlags(t *testing.T) {
	for _, a := range [][]string{
		{"connect", "--invite", "file", "url"}, {"run", "x", "--dry-run"}, {"search", "file", "--limit", "0"},
		{"app", "stop", "x", "--input", "{}"}, {"config", "get", "--set", "x=y"},
		{"upgrade", "x", "--restart", "--dry-run"}, {"install", "x", "--name", "other"},
		{"install", "x", "--run", "--input", "{}", "--set", "x=y"},
	} {
		var b bytes.Buffer
		if e := run(a, &b, &b); e == nil {
			t.Fatal(a)
		}
	}
}

func TestInstallPlanWorker(t *testing.T) {
	if os.Args[len(os.Args)-1] != "install-plan-worker" {
		return
	}
	var start protocol.Frame
	if json.NewDecoder(os.Stdin).Decode(&start) != nil || start.Type != "start" || start.Config["port"] != float64(8000) {
		os.Exit(2)
	}
	_ = json.NewEncoder(os.Stdout).Encode(protocol.Frame{Type: "ready", Protocol: protocol.Version})
	_, _ = io.Copy(io.Discard, os.Stdin)
	os.Exit(0)
}

func TestInstallChecksApprovedPlan(t *testing.T) {
	config := filepath.Join(t.TempDir(), "oic.yaml")
	command := func(out io.Writer, args ...string) error {
		return run(append([]string{"--config", config}, args...), out, io.Discard)
	}
	// Exercise the authenticated controller and the real installer in local-only mode.
	done := make(chan error, 1)
	go func() { done <- command(io.Discard, "start", "--foreground") }()
	for deadline := time.Now().Add(5 * time.Second); command(io.Discard, "packages") != nil; {
		select {
		case err := <-done:
			t.Fatalf("OIC exited during startup: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatal("OIC did not start")
		}
	}
	t.Cleanup(func() {
		if err := command(io.Discard, "stop"); err != nil {
			t.Error(err)
		} else if err := <-done; err != nil {
			t.Error(err)
		}
	})
	source := filepath.Join(t.TempDir(), "app.yaml")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	worker, _ := json.Marshal([]string{exe, "-test.run=^TestInstallPlanWorker$", "--", "install-plan-worker"})
	manifest := "version: 2\napp: {code: sample, version: '1'}\nruntime: {command: " + string(worker) + "}\n"
	if err := os.WriteFile(source, []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	install := func(args ...string) map[string]any {
		t.Helper()
		var out bytes.Buffer
		if err := command(&out, append([]string{"install", source}, args...)...); err != nil {
			t.Fatal(err)
		}
		var result map[string]any
		if err := json.Unmarshal(out.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	preview := install("--dry-run", "--run", "--input", `{"port":8000}`)
	id := preview["plan_id"].(string)
	for _, args := range [][]string{
		{"--plan-id", id, "--run", "--input", `{"port":8001}`},
		{"--plan-id", id, "--run", "--name", "other", "--input", `{"port":8000}`},
		{"--plan-id", id},
		{"--plan-id", id, "--dry-run"},
		{"--plan-id", id, "--plan-id", id},
	} {
		err := command(io.Discard, append([]string{"install", source}, args...)...)
		if err == nil || !strings.Contains(err.Error(), "plan") {
			t.Fatalf("expected a plan error for %v, got %v", args, err)
		}
	}
	if err := command(io.Discard, "inspect", "sample"); err == nil {
		t.Fatal("unapproved package was installed")
	}
	result := install("--plan-id", id, "--sha256", preview["sha256"].(string), "--run", "--input", `{"port":8000}`)
	if result["installed"] != true || result["plan_id"] != id || result["instances"].([]any)[0].(map[string]any)["ready"] != true {
		t.Fatalf("unexpected installation receipt: %v", result)
	}
}
