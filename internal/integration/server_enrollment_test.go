package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestServerEnrollmentCLI(t *testing.T) {
	cli := os.Getenv("OIC_TEST_BINARY")
	if cli == "" {
		t.Skip("set OIC_TEST_BINARY to a built OIC executable")
	}
	t.Setenv("TRIAL_ENROLL", "trial-issuer")
	d, ca := testOIS(t, "server_enrollment: {issuer_env: TRIAL_ENROLL}\n")
	invite := d.post("/api/v1/host/enrollments", "trial-issuer", map[string]string{"name": "Runner"})
	invite["url"] = d.server.URL
	dir := t.TempDir()
	path := filepath.Join(dir, "invitation.json")
	raw, err := json.Marshal(invite)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	challenge := protocol.ID("")
	run := func(args ...string) []byte {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, cli, append([]string{"--config", filepath.Join(dir, "oic.yaml"), "--json", "--non-interactive"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "OI_TRIAL_ADMIN=", "TRIAL_ENROLL=")
		if args[0] == "prove" {
			data, _ := json.Marshal(map[string]string{"challenge": challenge})
			cmd.Stdin = bytes.NewReader(data)
		}
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("oic %s: %v", args[0], err)
		}
		if bytes.Contains(b, []byte(invite["poll_token"].(string))) || bytes.Contains(b, []byte("oi_host_")) || bytes.Contains(b, []byte(challenge)) {
			t.Fatal("OIC exposed a private credential")
		}
		return b
	}
	connect := func() { run("connect", "--invite", path, "--ca-file", ca) }
	connect()
	t.Cleanup(func() { run("stop") })
	check := func() bool {
		var d struct {
			Host        string
			Connections []struct {
				Instance                      string `json:"instance_id"`
				Channel                       string `json:"channel_id"`
				Connected, Registered, Paused bool
			}
		}
		if err := json.Unmarshal(run("connections"), &d); err != nil {
			t.Fatal(err)
		}
		if d.Host != invite["host_id"] || len(d.Connections) != 1 {
			t.Fatal("unexpected host or connection count")
		}
		p := d.Connections[0]
		return p.Instance == invite["instance_id"] && p.Channel == invite["channel_id"] && p.Connected && p.Registered && !p.Paused
	}
	awaitRegistration := func() {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); !check(); {
			if time.Now().After(deadline) {
				t.Fatal("OIC did not register the invited channel")
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	awaitRegistration()
	body := run("prove", "--connection", "default", "--expect-host", invite["host_id"].(string), "--expect-instance", invite["instance_id"].(string), "--input", "-")
	var proof map[string]any
	if json.Unmarshal(body, &proof) != nil || proof["host_id"] != invite["host_id"] || proof["instance_id"] != invite["instance_id"] || proof["channel_id"] != invite["channel_id"] || proof["expires_at"] == nil {
		t.Fatal("unexpected host proof")
	}
	payload, _ := json.Marshal(map[string]any{"challenge": challenge, "host_id": invite["host_id"], "channel_id": invite["channel_id"]})
	r, err := http.NewRequestWithContext(t.Context(), "POST", d.server.URL+"/api/v1/host/enrollments/verify", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Loom-Expected-Instance", invite["instance_id"].(string))
	r.Header.Set("Authorization", "Bearer trial-issuer")
	r.Header.Set("Content-Type", "application/json")
	res, err := d.server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatal("could not consume host proof", res.StatusCode)
	}
	connect()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	run("stop")
	run("start")
	awaitRegistration()
}
