package integration

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/wyw-ai/loom-oi/internal/oic"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// No Registry, workspace, shell, or general OIC management grant. The only
// application an enrolled consumer can use is the approved Bundle entry.
func TestDelegatedBundleBootstrap(t *testing.T) {
	type obj = map[string]any
	t.Setenv("OI_TEST_ISSUER", "issuer-test")
	t.Setenv("OI_TEST_CONSUMER", "consumer-test")
	d, ca := testOIS(t, "device_invites: {issuer_env: OI_TEST_ISSUER, consumer_env: OI_TEST_CONSUMER, managed_app: workspace-manager, capability: loom.workspace.v1}\n")
	const subject = "fixture-owner"
	invite := d.post("/api/v1/host/invitations", "issuer-test", obj{"subject": subject})
	invite["url"] = d.server.URL
	host := invite["host_id"].(string)
	dir := t.TempDir()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	write := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		check(os.WriteFile(path, data, 0600))
		return path
	}
	raw, err := json.Marshal(invite)
	check(err)
	cfg := filepath.Join(dir, "oic.yaml")
	_, err = oic.Pair(t.Context(), cfg, "", oic.PairOptions{Invite: write("invitation.json", raw), CAFile: ca, NonInteractive: true})
	check(err)
	exe, err := os.Executable()
	check(err)
	log := filepath.Join(dir, "recorded")
	var archive bytes.Buffer
	z := zip.NewWriter(&archive)
	add := func(path string, value any) {
		t.Helper()
		w, e := z.Create(path)
		check(e)
		check(json.NewEncoder(w).Encode(value))
	}
	add("bundle.yaml", obj{"version": 1, "bundle": obj{"code": "suite", "version": "1.2.0"},
		"packages": []obj{{"path": "entry/app.yaml"}}, "instances": []obj{{"id": "today-use", "package": "today-use", "autostart": true}}})
	add("entry/app.yaml", obj{"version": 1, "app": obj{"code": "today-use", "version": "1.0.0"},
		"runtime": obj{"command": []string{exe, "-test.run=^TestEventWorkerProcess$", "--", "event-worker", "today-use", log}},
		"actions": obj{"record_message": obj{"description": "Record a short note", "handler": "record_message", "input_schema": obj{"type": "object", "properties": obj{"text": obj{"type": "string"}}}}}})
	check(z.Close())
	digest := fmt.Sprintf("%x", sha256.Sum256(archive.Bytes()))
	release := oic.BootstrapRelease{Kind: "bundle", Name: "suite", Version: "1.2.0", Platform: runtime.GOOS, Arch: runtime.GOARCH,
		URL: write("suite.zip", archive.Bytes()), SHA256: digest, Size: int64(archive.Len()), EntryApp: "today-use", Capabilities: []string{"notes"}}
	_, profile, err := oic.AppManagementTarget(cfg, "default")
	check(err)
	check(oic.SetAppManagement(cfg, host, profile, &oic.AppManagementGrant{Publisher: "lab", Bootstrap: []oic.BootstrapRelease{release}}))
	d.host, _ = startConnectedDevice(t, cfg, "default")
	d.waitFor("oic")
	call := func(action string, args obj) obj {
		t.Helper()
		data, e := json.Marshal(obj{"subject": subject, "arguments": args})
		check(e)
		req, e := http.NewRequestWithContext(t.Context(), "POST", d.server.URL+"/api/v1/host/devices/"+host+"/actions/"+action, bytes.NewReader(data))
		check(e)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer issuer-test")
		req.Header.Set("Loom-Expected-Instance", profile.InstanceID)
		resp, e := d.server.Client().Do(req)
		check(e)
		defer resp.Body.Close()
		var value obj
		check(json.NewDecoder(resp.Body).Decode(&value))
		if resp.StatusCode != 200 {
			t.Fatal(action, resp.StatusCode, value["error"])
		}
		if strings.Contains(fmt.Sprint(value), dir) {
			t.Fatal("exposed a local path")
		}
		return value["result"].(obj)
	}
	search := call("search_packages", obj{"keyword": "manage notes"})
	if rows := search["items"].([]any); len(rows) != 1 || rows[0].(obj)["publisher_allowed"] != true {
		t.Fatal("expected trusted entry")
	}
	args := obj{"source": "bundle/lab/suite", "version": "1.2.0", "sha256": digest, "instance": obj{"name": "today-use"}}
	unapproved := call("plan_install", args)
	call("install_app", obj{"plan_id": unapproved["plan_id"]})
	d.waitFor("today-use")
	if len(d.catalog("consumer-test")) != 0 {
		t.Fatal("installation alone granted consumer access")
	}
	args["grant"] = true
	p := call("plan_install", args)
	if !strings.HasPrefix(p["plan_id"].(string), "dev1.") || len(d.catalog("consumer-test")) != 0 {
		t.Fatal("preview must have a sealed plan and no consumer access")
	}
	result := call("install_app", obj{"plan_id": p["plan_id"]})
	if result["installed"] != true || result["packages"].([]any)[0].(obj)["version"] != "1.0.0" {
		t.Fatal("incorrect Bundle receipt")
	}
	d.waitFor("today-use")
	rows := d.catalog("consumer-test")
	if len(rows) != 1 || rows[0]["id"] != protocol.DeviceInstanceRef(host, "today-use") || rows[0]["ready"] != true {
		t.Fatal("unexpected catalog", rows)
	}
	d.post("/api/v1/exec", "consumer-test", boundInput(rows[0], "record_message", obj{"text": "817"}))
	value, err := os.ReadFile(log)
	check(err)
	if string(value) != "817" {
		t.Fatal("worker not invoked")
	}
}
