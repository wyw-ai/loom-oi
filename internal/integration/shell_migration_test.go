//go:build oiapps

package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wyw-ai/loom-oi/internal/ois"
)

// Exercise the deploy script against persisted legacy bindings, then against the
// native Service created by its first PUT. A rerun must leave the Service alone.
func TestShellDeploymentMigration(t *testing.T) {
	const bootstrap = `version: 1
channels:
  linux-151: {expected_host_id: linux-151}
  windows-local: {expected_host_id: windows-local}
tools:
  linux_alias: {source: {channel: linux-151, app: bash, action: exec_command}, description: "Custom Bash description", input_schema: {type: object}}
  windows_alias: {source: {channel: windows-local, app: powershell, action: write_stdin}, input_schema: {type: object}}
  other_action: {source: {channel: linux-151, app: bash, action: custom_action}, input_schema: {type: object}}
  other_app: {source: {channel: windows-local, app: third-party, action: exec_command}, input_schema: {type: object}}
vmcps:
  workbench: {tools: [linux_alias, windows_alias, other_action, other_app], access: {credential_env: WORKBENCH_TOKEN}}
  custom: {tools: [linux_alias]}
`
	cfg := filepath.Join(t.TempDir(), "ois.yaml")
	if err := os.WriteFile(cfg, []byte(bootstrap), 0600); err != nil {
		t.Fatal(err)
	}
	center, err := ois.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer center.Close()
	var puts atomic.Int32
	handler := center.Handler()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && r.URL.Path == "/api/v1/services/workbench" {
			puts.Add(1)
		}
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	read := func(id string) ois.Service {
		t.Helper()
		res, err := server.Client().Get(server.URL + "/api/v1/services/" + id)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var svc ois.Service
		if err := json.NewDecoder(res.Body).Decode(&svc); err != nil || res.StatusCode != 200 {
			t.Fatalf("read %s: HTTP %d, %v", id, res.StatusCode, err)
		}
		return svc
	}
	beforeOther := read("custom")
	want := read("workbench")
	t.Setenv("SHELL_TEST_OIS_URL", server.URL)
	run := func(owned string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		const script = `
$ErrorActionPreference = 'Stop'
Import-Module ../../scripts/McpClient.psm1
Import-Module ../../scripts/ShellDeployment.psm1
$client = New-LoomHttpClient
try {
    $null = Update-LoomShellWorkbench -Client $client -BaseUrl $env:SHELL_TEST_OIS_URL -OwnedChannels ($env:SHELL_TEST_CHANNELS -split ',')
} finally { $client.Dispose() }
`
		cmd := exec.CommandContext(ctx, "pwsh", "-NoProfile", "-NonInteractive", "-Command", script)
		cmd.Env = append(os.Environ(), "SHELL_TEST_CHANNELS="+owned)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("migration: %v\n%s", err, out)
		}
	}
	// Only the deployment-owned Linux package has been verified so far.
	run("linux-151")
	want.Actions[0].Source.App = "shell"
	if got := read("workbench"); !reflect.DeepEqual(got, want) {
		t.Fatalf("partial migration changed unrelated fields: %+v", got)
	}
	run("linux-151,windows-local")
	want.Actions[1].Source.App = "shell"
	run("linux-151,windows-local")
	if got := read("workbench"); !reflect.DeepEqual(got, want) || puts.Load() != 2 {
		t.Fatalf("unexpected final Service or PUT count %d: %+v", puts.Load(), got)
	}
	if got := read("custom"); !reflect.DeepEqual(got, beforeOther) {
		t.Fatalf("unrelated Service changed: %+v", got)
	}
}
