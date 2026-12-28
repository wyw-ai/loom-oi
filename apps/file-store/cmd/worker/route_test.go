package main

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"golang.org/x/net/webdav"
)

// Optional full route check against built OIS, OIC and both manifests. All
// credentials, mounts, daemon state and managed objects belong to this test.
func TestInstanceRoutes(t *testing.T) {
	bin, dist := os.Getenv("LOOM_TEST_OI_BIN"), os.Getenv("LOOM_TEST_FILE_STORE_DIST")
	if bin == "" || dist == "" {
		t.Skip("set LOOM_TEST_OI_BIN and LOOM_TEST_FILE_STORE_DIST to absolute build paths")
	}
	root := t.TempDir()
	local := t.TempDir()
	dav := httptest.NewServer(&webdav.Handler{Prefix: "/dav", FileSystem: webdav.Dir(t.TempDir()), LockSystem: webdav.NewMemLS()})
	t.Cleanup(dav.Close)
	type obj = map[string]any
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	origin := "http://" + addr
	grant := func(app, token string, names []string) obj {
		return obj{"channel": "host", "app": app, "actions": names, "access": obj{"credential_env": token}}
	}
	ois := obj{"version": 1, "state_dir": ".ois", "server": obj{"listen": addr, "public_url": origin, "data_file": "state.json"},
		"admin": obj{"token_env": "TRIAL_ADMIN"}, "channels": obj{"host": obj{"credential_env": "TRIAL_LINK", "expected_host_id": "host"}},
		"instance_grants": []obj{grant("file-store", "TRIAL_WORK", []string{"put_file", "list_directory", "lookup_file", "get_file"}),
			grant("file-store-maintenance", "TRIAL_CARE", maintenanceActions)}}
	// Pin this standalone fixture to OIS's local (unpackaged) instance refs.
	refFor := func(app string) string { return "inst-" + fingerprint([]string{"host", "host", app, ""})[:30] }
	work, care := refFor("file-store"), refFor("file-store-maintenance")
	policy := retentionPolicy{"music", 60, 3600}
	g := maintenanceGrant{InstanceRef: care, Identity: "consumer:" + care + ":TRIAL_CARE", SourceInstanceRef: work,
		SourceIdentity: "consumer:" + work + ":TRIAL_WORK", Prefix: "songs", Actions: maintenanceActions}
	oic := obj{"version": 1, "state_dir": ".oic", "host": obj{"id": "host", "name": "host"}, "channel": obj{"id": "host"}, "ois": obj{"url": origin, "credential_env": "TRIAL_LINK"},
		"app_config": obj{"file-store": config{Root: local, Store: "temporary", WebDAVURL: dav.URL + "/dav/", Retention: &policy},
			"file-store-maintenance": config{Store: "temporary", WebDAVURL: dav.URL + "/dav/", Retention: &policy, Maintenance: &g}}}
	preview := os.Getenv("LOOM_TEST_FILE_STORE_PREVIEW")
	if preview != "" {
		ois["instance_grants"] = append(ois["instance_grants"].([]obj), grant("filesystem", "TRIAL_WORK", []string{"view_image"}), grant("computer-use", "TRIAL_WORK", []string{"screenshot"}))
		oic["workspace_roles"] = obj{"filesystem": obj{"disabled": true}}
		oic["app_config"].(obj)["filesystem"] = obj{"root": local, "read_only": true}
	}
	tokens := map[string]string{"TRIAL_WORK": unique(), "TRIAL_CARE": unique(), "TRIAL_ADMIN": unique(), "TRIAL_LINK": unique()}
	var baseEnv []string
	for _, k := range []string{"WINDIR", "SYSTEMROOT", "TEMP", "TMP", "TMPDIR", "PATH"} {
		if v, ok := os.LookupEnv(k); ok {
			baseEnv = append(baseEnv, k+"="+v)
		}
	}
	launch := func(role string, cfg obj) func(...string) *exec.Cmd {
		t.Helper()
		executable := filepath.Join(bin, role)
		if runtime.GOOS == "windows" {
			executable += ".exe"
		}
		file := filepath.Join(root, role+".yaml")
		payload, _ := json.Marshal(cfg)
		if err := os.WriteFile(file, payload, 0600); err != nil {
			t.Fatal(err)
		}
		command := func(args ...string) *exec.Cmd {
			cmd := exec.Command(executable, append([]string{"--config", file}, args...)...)
			cmd.Dir = root
			cmd.Env = append([]string{}, baseEnv...)
			for k, v := range tokens {
				if role == "ois" || k == "TRIAL_LINK" {
					cmd.Env = append(cmd.Env, k+"="+v)
				}
			}
			return cmd
		}
		process := command("start", "--foreground")
		process.Stderr = os.Stderr
		if err := process.Start(); err != nil {
			t.Fatal(err)
		}
		exited := make(chan error, 1)
		go func() { exited <- process.Wait() }()
		t.Cleanup(func() {
			stop := command("stop")
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			done := make(chan error, 1)
			if err := stop.Start(); err != nil {
				done <- err
			} else {
				go func() { done <- stop.Wait() }()
			}
			select {
			case err := <-exited:
				if err != nil {
					t.Error(err)
				}
			case <-ctx.Done():
				_ = process.Process.Kill()
				t.Error("test service did not stop")
			}
			select {
			case err := <-done:
				if err != nil {
					t.Error(err)
				}
			case <-ctx.Done():
				if stop.Process != nil {
					_ = stop.Process.Kill()
					<-done
				}
			}
		})
		for range 100 {
			if _, err := os.Stat(filepath.Join(root, "."+role, "control.json")); err == nil && command("status").Run() == nil {
				return command
			}
			time.Sleep(70 * time.Millisecond)
		}
		t.Fatalf("%s did not start", role)
		return nil
	}
	launch("ois", ois)
	client := launch("oic", oic)
	manifests := []string{filepath.Join(dist, "app.yaml"), filepath.Join(dist, "maintenance.yaml")}
	if preview != "" {
		manifests = append(manifests, os.Getenv("OI_FILESYSTEM_MANIFEST"), captureFixture(t, local))
	}
	for _, manifest := range manifests {
		out, err := client("load", manifest).CombinedOutput()
		if err != nil {
			t.Fatalf("load %s: %v %s", manifest, err, out)
		}
	}
	httpClient := http.Client{Timeout: 10 * time.Second}
	discover := func(token, instance string) obj {
		t.Helper()
		for range 80 {
			req, _ := http.NewRequest("GET", origin+"/api/v1/consumer/instances", nil)
			req.Header.Set("Authorization", "Bearer "+tokens[token])
			res, err := httpClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			var directory struct{ Instances []obj }
			err = json.NewDecoder(res.Body).Decode(&directory)
			res.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range directory.Instances {
				if row["id"] == instance {
					return row
				}
			}
			time.Sleep(75 * time.Millisecond)
		}
		t.Fatalf("instance %s not published", instance)
		return nil
	}
	rows := map[string]obj{work: discover("TRIAL_WORK", work), care: discover("TRIAL_CARE", care)}
	if preview != "" {
		discover("TRIAL_WORK", refFor("computer-use"))
		discover("TRIAL_WORK", refFor("filesystem"))
		t.Run("MCPPreview", func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "pwsh", "-NoProfile", "-File", preview, "-McpUrl", origin+"/mcp", "-Channel", "host", "-OutputRoot", t.TempDir())
			cmd.Env = append(baseEnv, "WORKBENCH_TOKEN="+tokens["TRIAL_WORK"])
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, out)
			}
		})
	}
	call := func(instance, token, action string, args obj, wantStatus int) obj {
		t.Helper()
		row := rows[instance]
		var source any
		for _, item := range row["actions"].([]any) {
			if item.(obj)["name"] == action {
				source = item.(obj)["source"]
			}
		}
		if source == nil {
			t.Fatalf("missing action %s in %v", action, row)
		}
		data, _ := json.Marshal(obj{"instance_ref": instance, "action": action, "arguments": args, "idempotency_key": unique(),
			"expected_revision": row["revision"], "expected_source": source})
		req, _ := http.NewRequest("POST", origin+"/api/v1/exec", bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tokens[token])
		res, err := httpClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var output obj
		if err := json.NewDecoder(res.Body).Decode(&output); err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != wantStatus {
			t.Fatalf("%s status %d: %+v", action, res.StatusCode, output)
		}
		result, _ := output["result"].(obj)
		return result
	}
	call(work, "TRIAL_WORK", "list_directory", obj{"store_dir": "."}, http.StatusOK)
	if err := os.WriteFile(filepath.Join(local, "song"), []byte("test music"), 0600); err != nil {
		t.Fatal(err)
	}
	song := call(work, "TRIAL_WORK", "put_file", obj{"path": "song", "store_path": "songs/a"}, http.StatusOK)
	ref := song["file_ref"]
	call(work, "TRIAL_WORK", "get_file", obj{"file_ref": ref, "dest": "copy"}, http.StatusOK)
	cut := obj{"before": time.Now().Add(time.Hour)}
	call(care, "TRIAL_WORK", "list_expiring", cut, http.StatusUnauthorized)
	result := call(care, "TRIAL_CARE", "list_expiring", cut, http.StatusOK)
	if len(result["entries"].([]any)) != 1 {
		t.Fatal(result)
	}
	call(care, "TRIAL_CARE", "extend_retention", obj{"file_ref": ref, "until": time.Now().Add(5 * time.Minute), "expected_revision": 1, "request_id": "keep"}, http.StatusOK)
	call(care, "TRIAL_CARE", "revoke_read", obj{"file_ref": ref, "expected_revision": 2, "request_id": "stop"}, http.StatusOK)
	op := call(care, "TRIAL_CARE", "get_operation", obj{"request_id": "stop"}, http.StatusOK)
	if op["result"] != "revoked" {
		t.Fatal(op)
	}
	call(work, "TRIAL_WORK", "lookup_file", obj{"store_path": "songs/a"}, http.StatusNotFound)
	call(work, "TRIAL_WORK", "get_file", obj{"file_ref": ref, "dest": "denied"}, http.StatusNotFound)
	if _, err := os.Stat(filepath.Join(local, "denied")); !os.IsNotExist(err) {
		t.Fatal("published after withdrawal")
	}
}

// Never touch a desktop during unattended acceptance. The capture stand-in
// returns a generated test PNG. File Store and Filesystem run their real workers.
func captureFixture(t *testing.T, local string) string {
	t.Helper()
	dir := t.TempDir()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(local, "sample.png"), buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	const worker = `import json, sys
json.loads(input())
print(json.dumps(dict(type="ready",protocol=1,handlers=["screenshot"])),flush=True)
for raw in sys.stdin:
    frame=json.loads(raw)
    if frame["type"]=="invoke":
        print(json.dumps(dict(type="result",call_id=frame["call_id"],result=dict(path="sample.png",width=8,height=8))),flush=True)
`
	const manifest = `version: 1
app: {code: computer-use}
runtime: {command: [python, -B, capture.py]}
actions:
  screenshot:
    description: Return a test image from the temporary fixture directory.
    input_schema: {type: object, properties: {}, additionalProperties: false}
`
	for name, data := range map[string]string{"app.yaml": manifest, "capture.py": worker} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "app.yaml")
}
