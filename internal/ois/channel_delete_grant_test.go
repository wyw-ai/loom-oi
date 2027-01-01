package ois

import (
	"testing"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// A temporary withdrawal keeps every identity for a later incremental
// approval. Deleting the channel retires only the identities that depended
// on it and hold nothing else.
func TestChannelDeletionRetiresOnlyDependentIdentities(t *testing.T) {
	f := testFixture(t, func(c *Config) { c.InstanceGrants = nil })
	const admin = "secret-admin"
	const catalog = "/api/v1/consumer/instances"
	const linux, windows = "linux-151", "windows-local"
	alpha, beta := testRef(linux, "alpha"), testRef(windows, "beta")
	linuxClient := f.connectWithApps(linux, fakeApps("alpha"))
	windowsClient := f.connectWithApps(windows, fakeApps("beta"))
	issue := func(instances ...string) (string, string) {
		t.Helper()
		p := f.must("POST", "/api/v1/consumer/pairings", "", map[string]any{}, 201).data
		a := f.must("POST", p["verification_path"].(string)+"/approve", admin, map[string]any{"user_code": p["user_code"], "instances": instances}, 200)
		token := f.must("POST", "/api/v1/consumer/pairings/"+p["id"].(string)+"/token", "", map[string]any{"device_code": p["device_code"]}, 200)
		return a.data["grant_id"].(string), token.data["access_token"].(string)
	}
	onlyA, bearerA := issue(alpha)
	wide, bearerWide := issue(alpha, beta)
	onlyB, bearerB := issue(beta)
	check := func(bearer, grant string, n int) {
		t.Helper()
		r := f.must("GET", catalog+"?limit=10", bearer, nil, 200)
		if r.data["grant_id"] != grant || len(r.data["instances"].([]any)) != n {
			t.Fatalf("grant %s: unexpected consumer discovery: %s", grant, r.raw)
		}
	}
	listed := func(grant string) ([]string, bool) {
		t.Helper()
		for _, g := range f.must("GET", "/api/v1/consumer/grants", admin, nil, 200).data["grants"].([]any) {
			row := g.(map[string]any)
			if row["id"] != grant {
				continue
			}
			members := row["instances"].([]any)
			ids := make([]string, 0, len(members))
			for _, member := range members {
				ids = append(ids, member.(string))
			}
			return ids, true
		}
		return nil, false
	}
	register := func(app string) {
		t.Helper()
		if err := linuxClient.WriteJSON(protocol.Frame{Type: "register", Host: &protocol.HostInfo{ID: linux, Name: linux, OS: "linux", Arch: "amd64"}, Apps: fakeApps(app)}); err != nil {
			t.Fatal(err)
		}
		if frame := readTestFrame(t, linuxClient); frame.Type != "registered" {
			t.Fatal(frame.Type)
		}
	}
	offline := func(channel string) {
		t.Helper()
		awaitCondition(t, func() bool { f.s.mu.RLock(); defer f.s.mu.RUnlock(); return f.s.live[channel] == nil })
	}
	check(bearerA, onlyA, 1)
	check(bearerWide, wide, 2)
	check(bearerB, onlyB, 1)
	// A temporary withdrawal removes the permission and keeps the identity.
	register("gamma")
	check(bearerA, onlyA, 0)
	check(bearerWide, wide, 1)
	if ids, ok := listed(onlyA); !ok || len(ids) != 0 {
		t.Fatalf("dormant identity not listed: %v %v", ids, ok)
	}
	// The republished instance is approved incrementally into the same identity.
	register("alpha")
	req := map[string]any{"host": linux, "app": "alpha", "instance_ref": alpha, "dry_run": true}
	path := "/api/v1/consumer/grants/" + onlyA + "/extend"
	commit := map[string]any{"host": linux, "app": "alpha", "instance_ref": alpha, "revision": f.must("POST", path, admin, req, 200).data["revision"]}
	f.must("POST", path, admin, commit, 200)
	check(bearerA, onlyA, 1)
	// Withdraw first, then delete the channel: the dormant identity goes with
	// it while the identity that still reaches another channel stays.
	register("gamma")
	check(bearerA, onlyA, 0)
	linuxClient.Close()
	offline(linux)
	f.must("DELETE", "/api/v1/channels/"+linux, admin, nil, 204)
	f.must("GET", catalog+"?limit=10", bearerA, nil, 401)
	check(bearerWide, wide, 1)
	if _, ok := listed(onlyA); ok {
		t.Fatal("identity survived the deletion of its only channel")
	}
	if ids, ok := listed(wide); !ok || len(ids) != 1 || ids[0] != beta {
		t.Fatalf("identity with another channel lost it: %v %v", ids, ok)
	}
	// A direct deletion retires the identities whose last dependency it was.
	windowsClient.Close()
	offline(windows)
	f.must("DELETE", "/api/v1/channels/"+windows, admin, nil, 204)
	f.must("GET", catalog+"?limit=10", bearerB, nil, 401)
	f.must("GET", catalog+"?limit=10", bearerWide, nil, 401)
	if grants := f.must("GET", "/api/v1/consumer/grants", admin, nil, 200).data["grants"].([]any); len(grants) != 0 {
		t.Fatalf("identities without any scope survived: %v", grants)
	}
}
