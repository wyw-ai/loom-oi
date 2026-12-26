package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// Local installation on an authenticated, non-enrolled Host is not approval
// for any existing consumer. Extend one pairing without exchanging its token.
func TestLocalPublicationAndExplicitGrantExtension(t *testing.T) {
	type obj = map[string]any
	d := pairDeviceTrial(t)
	pair := d.post("/api/v1/consumer/pairings", "", obj{})
	const initial = "oic-canfuu-windows"
	approved := d.post(pair["verification_path"].(string)+"/approve", "admin-secret", obj{"user_code": pair["user_code"], "instances": []string{initial}})
	grant := approved["grant_id"].(string)
	token := d.post("/api/v1/consumer/pairings/"+pair["id"].(string)+"/token", "", obj{"device_code": pair["device_code"]})["access_token"].(string)
	other := d.grant(initial)
	local := func(action string, body obj) obj {
		t.Helper()
		data, err := d.host.LocalManage(t.Context(), action, body)
		if err != nil {
			t.Fatal(action, err)
		}
		return data.(obj)
	}
	const app = "notes-demo"
	input := obj{"instance_id": app, "package": "today-use", "grant_id": grant, "connection": "default"}
	before := local("publication", input)
	if before["created"] != false || before["published"] != false || before["scope"] != nil || before["next"] != "review_install_plan" {
		t.Fatal(before)
	}
	if before["expected_identity"] != protocol.PairingIdentity(grant, before["instance_ref"].(string)) {
		t.Fatal(before)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "app.yaml")
	log := filepath.Join(t.TempDir(), "note")
	spec, err := json.Marshal(obj{"version": 1, "app": obj{"code": "today-use", "version": "1.0.0"},
		"runtime": obj{"command": []string{exe, "-test.run=^TestEventWorkerProcess$", "--", "event-worker", "today-use", log}},
		"actions": obj{"record_message": obj{"description": "Record a short note", "handler": "record_message", "input_schema": obj{"type": "object", "properties": obj{"text": obj{"type": "string"}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, spec, 0600); err != nil {
		t.Fatal(err)
	}
	p := local("plan_install", obj{"source": path, "instance": obj{"name": app, "config": obj{}}})
	local("install_app", obj{"plan_id": p["plan_id"]})
	d.waitFor(app)
	confirmed := local("publication", input)
	if confirmed["published"] != true || confirmed["instance_ref"] != before["instance_ref"] || confirmed["authorization"] != "unknown" || len(d.catalog(token)) != 1 {
		t.Fatal(confirmed)
	}
	req := confirmed["scope"].(map[string]string)
	path = "/api/v1/consumer/grants/" + grant + "/extend"
	review := d.post(path, "admin-secret", obj{"host": req["host"], "app": req["app"], "instance_ref": req["instance_ref"], "dry_run": true})
	if review["changed"] != false || review["granted"] != false || len(d.catalog(token)) != 1 {
		t.Fatal(review)
	}
	req["revision"] = review["revision"].(string)
	done := d.post(path, "admin-secret", req)
	if done["changed"] != true || done["granted"] != true || len(d.catalog(token)) != 2 || len(d.catalog(other)) != 1 {
		t.Fatal(done)
	}
	row := d.instance(token, req["host"], app)
	if row["id"] != before["instance_ref"] {
		t.Fatal("unexpected publication reference")
	}
	d.post("/api/v1/exec", token, boundInput(row, "record_message", obj{"text": "817"}))
	if value, err := os.ReadFile(log); err != nil || string(value) != "817" {
		t.Fatal("worker was not invoked", err)
	}
	d.call(token, initial, "oic", "get_host", obj{})
}
