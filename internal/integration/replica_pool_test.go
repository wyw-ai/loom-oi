package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// A real process exposes the generation and replica identity over a single
// ordinary Action. Delay on purpose so replacing a worker races with a call.
func TestPoolWorkerProcess(t *testing.T) {
	args := os.Args
	if len(args) < 2 || args[len(args)-2] != "pool-worker" {
		return
	}
	dec, enc := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	for {
		var frame protocol.Frame
		if dec.Decode(&frame) != nil {
			os.Exit(0)
		}
		switch frame.Type {
		case "start":
			enc.Encode(protocol.Frame{Type: "ready", Protocol: 1, Handlers: []string{"echo", "hidden"}})
		case "invoke":
			time.Sleep(15 * time.Millisecond)
			enc.Encode(protocol.ResultFrame(frame.CallID, map[string]any{"replica": os.Getenv("LOOM_OIC_REPLICA_ID"), "version": args[len(args)-1]}))
		default:
			os.Exit(2)
		}
	}
}

func TestReplicatedInstanceStableGrant(t *testing.T) {
	type obj = map[string]any
	t.Setenv("OI_POOL_CHANNEL", "pool-channel")
	t.Setenv("OI_POOL_READ", "pool-reader")
	d, ca := testOIS(t, `channels:
  origin: {expected_host_id: origin, credential_env: OI_POOL_CHANNEL}
instance_grants:
  - {channel: origin, app: pooled, access: {credential_env: OI_POOL_READ}, actions: [echo]}
`)
	write := func(name string, body obj) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), name)
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	cfg := write("oic.yaml", obj{"version": 1, "host": obj{"id": "origin"}, "channel": obj{"id": "origin"},
		"ois": obj{"url": d.server.URL, "name": "office", "credential_env": "OI_POOL_CHANNEL", "ca_file": ca}})
	d.host, _ = startConnectedDevice(t, cfg, "office")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	source := func(version string) string {
		action := obj{"description": "fixture", "input_schema": obj{"type": "object", "properties": obj{}}}
		return write("app.yaml", obj{"version": 1, "app": obj{"code": "sample", "version": version},
			"runtime": obj{"command": []string{exe, "-test.run=^TestPoolWorkerProcess$", "--", "pool-worker", version}},
			"actions": obj{"echo": action, "hidden": action}, "exports": obj{"actions": []string{"echo", "hidden"}}})
	}
	manage := func(verb string, input obj) obj {
		t.Helper()
		out, err := d.host.LocalManage(t.Context(), verb, input)
		if err != nil {
			t.Fatal(verb, err)
		}
		return out.(obj)
	}
	v1, v2 := source("1"), source("2")
	plan := manage("plan_install", obj{"source": v1, "instance": obj{"name": "pooled"}})
	manage("install_app", obj{"plan_id": plan["plan_id"]})
	d.waitFor("pooled")
	const token = "pool-reader"
	row := d.instance(token, "origin", "pooled")
	bound := boundInput(row, "echo", obj{})
	request := func() obj {
		t.Helper()
		res := d.post("/api/v1/exec", token, bound)
		got, ok := res["result"].(obj)
		if !ok {
			t.Fatal(res)
		}
		return got
	}
	roll := func(source string) obj {
		t.Helper()
		input := obj{"instance_id": "pooled", "source": source, "dry_run": true, "policy": obj{"replicas": 3, "max_surge": 1, "max_unavailable": 0, "drain_timeout": 5}}
		input["sha256"] = manage("rollout_instance", input)["sha256"]
		input["dry_run"] = false
		return input
	}
	manage("rollout_instance", roll(v1))
	check := func(version string) {
		t.Helper()
		d.waitFor("pooled")
		current := d.instance(token, "origin", "pooled")
		if current["id"] != row["id"] || len(current["actions"].([]any)) != 1 {
			t.Fatal("logical grant changed", current)
		}
		seen := map[any]bool{}
		for range 3 {
			result := request()
			if result["version"] != version || result["replica"] == "" {
				t.Fatal("bad generation", result)
			}
			seen[result["replica"]] = true
		}
		if len(seen) != 3 {
			t.Fatal("traffic did not reach all replicas", seen)
		}
	}
	check("1")
	next := roll(v2)
	done := make(chan error, 1)
	go func() { _, err := d.host.LocalManage(t.Context(), "rollout_instance", next); done <- err }()
	probes := 0
	for {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			check("2")
			t.Logf("%d successful OIS calls with original consumer grant during rollout", probes)
			return
		default:
			request()
			probes++
		}
	}
}
