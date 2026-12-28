package ois

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wyw-ai/loom-core/storage"
	"github.com/wyw-ai/loom-oi/internal/oic"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

const enrollmentPath = "/api/v1/host/enrollments"

func TestServerEnrollmentPolicy(t *testing.T) {
	empty := testFixture(t, func(c *Config) { c.Admin = AdminConfig{} })
	empty.must("GET", enrollmentPath, "", nil, 401)
	empty.must("POST", enrollmentPath, "", map[string]any{}, 401)
	t.Setenv("HOST_ISSUER", "enroller")
	f := testFixture(t, func(c *Config) {
		c.ServerEnrollment = &ServerEnrollmentConfig{IssuerEnv: "HOST_ISSUER"}
	})
	for _, token := range []string{"", "secret-linux", "secret-consumer"} {
		f.must("GET", enrollmentPath, token, nil, 401)
		f.must("POST", enrollmentPath, token, map[string]string{}, 401)
	}
	for _, path := range []string{"/api/v1/channels", "/api/v1/consumer/instances"} {
		f.must("GET", path, "enroller", nil, 403)
	}
	f.must("POST", invitePath, "enroller", map[string]string{"subject": "device"}, 403)
	remote := httptest.NewRequest("GET", "http://remote.example"+enrollmentPath, nil)
	remote.Header.Set("Authorization", "Bearer enroller")
	w := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(w, remote)
	if w.Code != 403 {
		t.Fatal("cleartext remote inventory accepted")
	}
	if r := f.request("POST", enrollmentPath, "enroller", map[string]string{}, map[string]string{"Loom-Expected-Instance": "other"}); r.status != 409 || r.errorCode() != "INSTANCE_CHANGED" {
		t.Fatal("server invitation not pinned to OIS")
	}
	for _, body := range []map[string]any{{"host_id": "wrong/id"}, {"host_id": strings.Repeat("a", 65)}, {"management_actions": []string{"install"}}, {"subject": "person"}} {
		f.must("POST", enrollmentPath, "enroller", body, 400)
	}
	f.must("POST", enrollmentPath, "enroller", map[string]string{"host_id": "linux-151"}, 409)
	inventory := f.must("GET", enrollmentPath, "enroller", nil, 200)
	if len(inventory.data["hosts"].([]any)) != 2 || strings.Contains(inventory.raw, "credential") || inventory.header.Get("Cache-Control") != "no-store" {
		t.Fatal("unexpected scope or caching of the enrollment inventory")
	}
	issue := func() (string, string) {
		obj := f.must("POST", enrollmentPath, "enroller", map[string]string{}, 201).data
		return obj["pairing_id"].(string), obj["poll_token"].(string)
	}
	old, poll := issue()
	f.must("GET", "/host/pair/"+old, "", nil, 410)
	f.s.mu.Lock()
	f.s.hostPairings[old].Expires = time.Now().Add(-time.Second)
	f.s.mu.Unlock()
	f.must("POST", "/api/v1/host/pairings/"+old+"/exchange", "", map[string]string{"poll_token": poll}, 410)
	old, poll = issue()
	t.Setenv("HOST_ISSUER", "replacement")
	f.must("POST", "/api/v1/host/pairings/"+old+"/exchange", "", map[string]string{"poll_token": poll}, 410)
	for _, val := range []string{"", "two words", "secret-admin"} {
		t.Setenv("HOST_ISSUER", val)
		if _, err := ReadConfig(f.config); err == nil {
			t.Fatal("invalid or shared server issuer accepted")
		}
	}
}

func TestServerEnrollmentStaticProof(t *testing.T) {
	f := testFixture(t, func(c *Config) {
		c.Channels["open"] = Channel{ExpectedHostID: "open"}
		c.Channels["node"] = Channel{ExpectedHostID: "different-host", CredentialEnv: "OIS_TEST_LINUX"}
	})
	instance := f.s.state.InstanceID
	challenge := protocol.ID("")
	for _, tc := range []struct{ host, channel, token string }{
		{"open", "open", ""},
		{"different-host", "node", "secret-linux"},
	} {
		link := f.dial(tc.host, tc.channel, tc.token)
		if readTestFrame(t, link).Type != "bound" {
			t.Fatal("channel did not bind")
		}
		if err := link.WriteJSON(protocol.Frame{Type: "register", Host: &protocol.HostInfo{ID: tc.host}}); err != nil {
			t.Fatal(err)
		}
		if readTestFrame(t, link).Type != "registered" {
			t.Fatal("channel did not register")
		}
		for _, app := range []string{"not-oic", "oic"} {
			frame := protocol.Frame{Type: "request", App: app, Action: "prove", Target: "host_enrollment", CallID: protocol.ID("call_"), Input: map[string]any{"instance_id": instance, "challenge": challenge}}
			if err := link.WriteJSON(frame); err != nil {
				t.Fatal(err)
			}
			reply := readTestFrame(t, link)
			if reply.Type != "request_result" || reply.CallID != frame.CallID || (reply.Error == nil) != (tc.token != "" && app == "oic") {
				t.Fatal("wrong proof scope")
			}
		}
	}
	// Both clients know the same nonce. Only the authenticated socket produced
	// a proof, and only one concurrent consumer may accept it.
	verify := func(host, channel string) int {
		r := f.request("POST", enrollmentPath+"/verify", "secret-admin", map[string]string{"host_id": host, "channel_id": channel, "challenge": challenge}, map[string]string{"Loom-Expected-Instance": instance})
		return r.status
	}
	if verify("open", "open") != 410 {
		t.Fatal("anonymous device produced a proof")
	}
	responses := make(chan int, 2)
	for range 2 {
		go func() { responses <- verify("different-host", "node") }()
	}
	status := []int{<-responses, <-responses}
	slices.Sort(status)
	if !slices.Equal(status, []int{200, 410}) {
		t.Fatal("concurrent confirmation was not single-use", status)
	}
}

func TestServerEnrollmentOIC(t *testing.T) {
	for _, mode := range []string{"new", "existing-local"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("HOST_ISSUER", "trial-issuer")
			f := testFixture(t, func(c *Config) {
				c.ServerEnrollment = &ServerEnrollmentConfig{IssuerEnv: "HOST_ISSUER"}
				if mode == "existing-local" {
					c.Core = &CoreConfig{Local: true, Realm: "test", Endpoint: "ois"}
				}
			})
			dir := t.TempDir()
			conf, file := filepath.Join(dir, "oic.yaml"), filepath.Join(dir, "invite.json")
			req := map[string]string{"name": "Runner"}
			if mode == "existing-local" {
				req["host_id"] = "existing"
				if err := oic.InitLocal(conf, "existing", "Preexisting"); err != nil {
					t.Fatal(err)
				}
			}
			invite := f.must("POST", enrollmentPath, "secret-admin", req, 201).data
			id := invite["host_id"].(string)
			if id == "" || id != invite["channel_id"] || invite["instance_id"] != f.s.state.InstanceID || mode == "existing-local" && id != "existing" {
				t.Fatal("wrong invitation identity")
			}
			invite["url"] = f.http.URL
			pair := func() (bool, error) {
				raw, _ := json.Marshal(invite)
				if err := os.WriteFile(file, raw, 0600); err != nil {
					t.Fatal(err)
				}
				return oic.Pair(t.Context(), conf, "", oic.PairOptions{Invite: file, NonInteractive: true})
			}
			for _, key := range []string{"instance_id", "channel_id"} {
				before := invite[key]
				invite[key] = "unrelated"
				if _, err := pair(); err == nil {
					t.Fatalf("accepted a different %s", key)
				}
				invite[key] = before
			}
			if changed, err := pair(); err != nil || !changed {
				t.Fatalf("pair: %v", err)
			}
			if changed, err := pair(); err != nil || changed {
				t.Fatalf("repeated pairing changed a local identity: %v", err)
			}
			f.must("POST", "/api/v1/host/pairings/"+invite["pairing_id"].(string)+"/exchange", "", map[string]any{"poll_token": invite["poll_token"]}, 410)
			f.must("POST", enrollmentPath, "secret-admin", map[string]string{"host_id": id}, 409)
			online := func() bool {
				r := f.must("GET", enrollmentPath, "secret-admin", nil, 200)
				hosts := r.data["hosts"].([]any)
				if len(hosts) != 3 {
					t.Fatal("unexpected host count")
				}
				for _, v := range hosts {
					x := v.(map[string]any)
					if x["host_id"] == id && x["channel_id"] == id && x["name"] == "Runner" {
						return x["online"].(bool)
					}
				}
				t.Fatal("missing channel")
				return false
			}
			if online() {
				t.Fatal("unregistered channel reported online")
			}
			stale := protocol.ID("")
			for pass := range 2 {
				h, err := oic.New(conf)
				if err != nil {
					t.Fatal(err)
				}
				c := h.Config()
				if c.Host.ID != id || c.Channel.ID != id || c.OIS.InstanceID != invite["instance_id"] || len(c.Management.Actions) != 0 || c.WorkspaceManager != nil || !slices.Equal(c.OIS.Apps, []string{"oic"}) {
					t.Fatal("unexpected Host identity, publication or permissions")
				}
				ctx, cancel := context.WithCancel(t.Context())
				t.Cleanup(cancel)
				done := make(chan error, 1)
				go func() { done <- h.Run(ctx) }()
				awaitCondition(t, online)
				testHostProof(t, f, h, id, c.OIS.InstanceID, stale, pass == 0)
				cancel()
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				awaitCondition(t, func() bool { return !online() })
			}
		})
	}
}

func testHostProof(t *testing.T, f *fixture, h *oic.Host, host, instance, stale string, first bool) {
	t.Helper()
	verify := func(token, id, ch, nonce, expected string) reply {
		return f.request("POST", enrollmentPath+"/verify", token, map[string]string{"host_id": id, "channel_id": ch, "challenge": nonce}, map[string]string{"Loom-Expected-Instance": expected})
	}
	prove := func(id, nonce string) (any, error) {
		return h.LocalManage(t.Context(), "cli:prove", map[string]any{"host_id": id, "instance_id": instance, "connection": "default", "challenge": nonce})
	}
	const issuer = "trial-issuer"
	if !first {
		if r := verify(issuer, host, host, stale, instance); r.status != 410 {
			t.Fatal("proof survived connection replacement")
		}
		return
	}
	challenge := protocol.ID("")
	if _, err := prove(host, "short"); err == nil {
		t.Fatal("invalid challenge accepted")
	}
	if _, err := prove("elsewhere", challenge); err == nil {
		t.Fatal("wrong host accepted")
	}
	if r := verify(issuer, host, host, challenge, instance); r.status != 410 {
		t.Fatal("online alone should not prove host control")
	}
	obj, err := prove(host, challenge)
	if err != nil {
		t.Fatal(err)
	}
	again, err := prove(host, challenge)
	if err != nil || obj.(map[string]any)["expires_at"] != again.(map[string]any)["expires_at"] {
		t.Fatal("proof retry changed the deadline")
	}
	for _, bad := range []struct {
		token, id, ch, nonce, expected string
		status                         int
	}{
		{"secret-consumer", host, host, challenge, instance, 401},
		{issuer, "windows-local", host, challenge, instance, 410},
		{issuer, host, "windows-local", challenge, instance, 410},
		{issuer, host, host, protocol.ID(""), instance, 410},
		{issuer, host, host, challenge, "other", 409},
		{issuer, host, host, challenge, "", 400},
	} {
		if r := verify(bad.token, bad.id, bad.ch, bad.nonce, bad.expected); r.status != bad.status {
			t.Fatalf("proof validation got %d want %d", r.status, bad.status)
		}
	}
	if r := verify(issuer, host, host, challenge, instance); r.status != 200 || r.data["verified"] != true || strings.Contains(r.raw, challenge) {
		t.Fatal("invalid proof receipt")
	}
	if _, err := prove(host, challenge); err == nil {
		t.Fatal("reissued consumed proof")
	}
	if r := verify(issuer, host, host, challenge, instance); r.status != 410 {
		t.Fatal("replayed proof")
	}
	expired := protocol.ID("")
	if _, err := prove(host, expired); err != nil {
		t.Fatal(err)
	}
	f.s.mu.Lock()
	key := storage.Digest(host, host, expired)
	v := f.s.state.HostProofs[key]
	v.Expires = time.Now().Add(-time.Second)
	f.s.state.HostProofs[key] = v
	f.s.mu.Unlock()
	if r := verify(issuer, host, host, expired, instance); r.status != 410 {
		t.Fatal("expired proof accepted")
	}
	if _, err := prove(host, stale); err != nil {
		t.Fatal(err)
	}
}
