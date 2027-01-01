package ois

import (
	"maps"
	"strings"
	"testing"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestExtendGrantRequiresSpecificReviewedLivePublication(t *testing.T) {
	f := testFixture(t, nil)
	const channel = "linux-151"
	const admin = "secret-admin"
	const catalog = "/api/v1/consumer/instances"
	client := f.connectWithApps(channel, append(fakeApps("alpha"), fakeApps("beta")...))
	issue := func() (string, string) {
		p := f.must("POST", "/api/v1/consumer/pairings", "", map[string]any{}, 201).data
		a := f.must("POST", p["verification_path"].(string)+"/approve", admin, map[string]any{"user_code": p["user_code"], "instances": []string{testRef(channel, "alpha")}}, 200)
		token := f.must("POST", "/api/v1/consumer/pairings/"+p["id"].(string)+"/token", "", map[string]any{"device_code": p["device_code"]}, 200)
		return a.data["grant_id"].(string), token.data["access_token"].(string)
	}
	grant, bearer := issue()
	other, otherBearer := issue()
	path := "/api/v1/consumer/grants/" + grant
	target := testRef(channel, "beta")
	req := map[string]any{"host": channel, "app": "beta", "instance_ref": target, "dry_run": true}
	check := func(b string, id string, n int) {
		t.Helper()
		r := f.must("GET", catalog+"?limit=10", b, nil, 200)
		if r.data["grant_id"] != id || len(r.data["instances"].([]any)) != n || strings.Contains(r.raw, "secret-") || n == 1 && strings.Contains(r.raw, target) {
			t.Fatal("unexpected consumer discovery")
		}
	}
	check(bearer, grant, 1)
	check(otherBearer, other, 1)
	if f.must("GET", catalog, "", nil, 200).data["grant_id"] != nil {
		t.Fatal("non-paired consumer received grant identifier")
	}
	f.must("POST", path+"/extend", bearer, req, 403)
	f.must("POST", path+"/extend", "secret-consumer", req, 401)
	f.must("POST", path+"/extend", "", req, 401)
	for field, invalid := range map[string]any{"host": "other", "app": "alpha", "instance_ref": testRef(channel, "alpha"), "dry_run": false, "revision": "wrong", "workspaces": true, "extra": false} {
		bad := maps.Clone(req)
		bad[field] = invalid
		code := 400
		if field == "host" || field == "app" || field == "instance_ref" {
			code = 409
		}
		f.must("POST", path+"/extend", admin, bad, code)
	}
	preview := f.must("POST", path+"/extend", admin, req, 200)
	if strings.Contains(preview.raw, "secret-") || strings.Contains(preview.raw, other) || strings.Contains(preview.raw, bearer) || len(preview.data["actions"].([]any)) != 2 {
		t.Fatal("unexpected preview")
	}
	commit := maps.Clone(req)
	delete(commit, "dry_run")
	commit["revision"] = preview.data["revision"]
	f.must("POST", "/api/v1/consumer/grants/"+other+"/extend", admin, commit, 409)
	check(bearer, grant, 1)
	register := func(apps []protocol.AppInfo) {
		t.Helper()
		if err := client.WriteJSON(protocol.Frame{Type: "register", Host: &protocol.HostInfo{ID: channel, Name: channel, OS: "linux", Arch: "amd64"}, Apps: apps}); err != nil {
			t.Fatal(err)
		}
		if frame := readTestFrame(t, client); frame.Type != "registered" {
			t.Fatal(frame.Type)
		}
	}
	apps := append(fakeApps("alpha"), fakeApps("beta")...)
	apps[1].Actions = apps[1].Actions[:1]
	register(apps)
	if r := f.must("POST", path+"/extend", admin, commit, 409); r.errorCode() != "REVIEW_STALE" {
		t.Fatal(r.errorCode())
	}
	check(bearer, grant, 1)
	commit["revision"] = f.must("POST", path+"/extend", admin, req, 200).data["revision"]
	f.must("POST", path+"/extend", admin, commit, 200)
	if f.must("POST", path+"/extend", admin, commit, 200).data["changed"] != false {
		t.Fatal("repeated apply changed scope")
	}
	check(bearer, grant, 2)
	check(otherBearer, other, 1)
	next, err := New(f.config)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	if !next.state.ConsumerGrants[secretDigest(bearer)].permits(target, Access{CredentialEnv: pairedOnly}) {
		t.Fatal("lost extension on restart")
	}
	// Publication withdrawal removes the added permission while preserving the
	// consumer identity; a fresh review can restore it after reappearance.
	register(fakeApps("alpha"))
	register(apps)
	check(bearer, grant, 1)
	commit["revision"] = f.must("POST", path+"/extend", admin, req, 200).data["revision"]
	f.must("POST", path+"/extend", admin, commit, 200)
	check(bearer, grant, 2)
	f.must("DELETE", path, admin, nil, 204)
	f.must("POST", path+"/extend", admin, commit, 404)
	check(otherBearer, other, 1)
}
