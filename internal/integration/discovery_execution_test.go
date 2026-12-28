package integration

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// Record samples and confirmed transitions from an isolated synthetic
// demonstrator. Do not pass scene selection or latent coordinates to Lua.
func discoveryClip(t *testing.T, command []string, scene, keys string) executionObject {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	reader, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	writer, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		writer.Close()
		if e := cmd.Wait(); e != nil {
			t.Error(e)
		}
	}()
	encode, decode := json.NewEncoder(writer), json.NewDecoder(reader)
	send := func(msg executionObject, expected string) executionObject {
		t.Helper()
		if err := encode.Encode(msg); err != nil {
			t.Fatal(err)
		}
		var res executionObject
		if err := decode.Decode(&res); err != nil {
			t.Fatal(err)
		}
		if res["type"] != expected {
			t.Fatal(res["error"])
		}
		if expected == "ready" {
			return nil
		}
		return res["result"].(executionObject)
	}
	surface := "sandbox-discovery"
	send(executionObject{"type": "start", "protocol": 1, "config": executionObject{"output_root": t.TempDir(), "action_surface": surface, "sandbox_scene": scene}}, "ready")
	grant := executionObject{"instance_ref": localRef("teacher", "computer-use"), "operation_id": protocol.ID("lesson_"), "controller_generation": 1,
		"surface_id": surface, "intent_revision": 1, "expires_at_ms": time.Now().Add(5 * time.Second).UnixMilli(),
		"program_id": "teacher", "revision": "one", "keys": []string{"w", "a", "s", "d"},
		"max_steps": len(keys), "max_duration_ms": 30, "max_observations": len(keys) + 1,
		"actions": []string{"capture_surface", "input_step", "stop_input"}}
	call := func(name string, input executionObject) executionObject {
		t.Helper()
		for _, field := range []string{"surface_id", "operation_id", "controller_generation", "intent_revision"} {
			input[field] = grant[field]
		}
		return send(executionObject{"type": "invoke", "handler": name, "call_id": protocol.ID("demo_"), "input": input,
			"context": executionObject{"instance_ref": grant["instance_ref"], "access_identity": "demonstrator", "execution_grant": grant}}, "result")
	}
	var frames, steps []executionObject
	for i := 0; i <= len(keys); i++ {
		view := call("capture_surface", executionObject{})
		frames = append(frames, executionObject{"samples": view["samples"], "frame_ref": view["frame_ref"],
			"frame_seq": view["frame_seq"], "observed_after_step": view["observed_after_step"]})
		if i < len(keys) {
			key := string(keys[i])
			input := executionObject{"keys": []string{key}, "layout_rev": view["layout_rev"], "step_seq": i + 1,
				"duration_ms": 10, "frame_ref": view["frame_ref"]}
			step := call("input_step", input)
			if step["step_seq"] != float64(i+1) || step["fenced"] != false {
				t.Fatal(step)
			}
			steps = append(steps, executionObject{"key": key, "step_seq": step["step_seq"], "frame_ref": view["frame_ref"]})
		}
	}
	stop := call("stop_input", executionObject{})
	if stop["fenced"] != true || stop["release_confirmed"] != true {
		t.Fatal(stop)
	}
	return executionObject{"frames": frames, "steps": steps}
}

func discoverMovement(t *testing.T, srv *httptest.Server, command []string, code, revision any) executionObject {
	t.Helper()
	demos := []executionObject{discoveryClip(t, command, "lesson-one", "wwdwwd"), discoveryClip(t, command, "lesson-two", "ssassa")}
	input := executionObject{"demonstrations": demos}
	learned := programAction(t, srv, "execute", executionObject{"code": code, "input": input}, 200)
	if learned["samples"] != nil || learned["frames"] != nil || learned["evidence"].(executionObject)["steps"] != float64(12) {
		t.Fatal("invalid discovery result")
	}
	first := demos[0]["frames"].([]executionObject)[0]
	replay := programAction(t, srv, "test_program", executionObject{"id": "walk", "revision": revision,
		"input": executionObject{"settings": learned, "observation": first, "intent": executionObject{}, "state": executionObject{}, "step_seq": 1}}, 200)
	if result := replay["result"].(executionObject); result["summary"] != "confirming" || result["keys"] != nil {
		t.Fatal("replay issued premature control")
	}
	return learned
}

func TestExecutionWorkersDiscovery(t *testing.T) {
	program, device := os.Getenv("LOOM_TEST_CODE_MODE"), os.Getenv("LOOM_TEST_COMPUTER_USE")
	if program == "" || device == "" {
		t.Skip("set LOOM_TEST_CODE_MODE and LOOM_TEST_COMPUTER_USE to worker binaries")
	}
	for _, remote := range []bool{false, true} {
		t.Run(map[bool]string{true: "two-OIC", false: "same-OIC"}[remote], func(t *testing.T) {
			server := runExecutionScenario(t, remote, map[string][]string{"code-mode": {program}, "computer-use": {device}}, false, "sandbox-discovery")
			args := executionObject{"operation_id": "demo"}
			await := func(match func(executionObject) bool) executionObject {
				t.Helper()
				var state executionObject
				for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
					state = programAction(t, server, "get_program_state", args, 200)
					if match(state) {
						return state
					}
					if state["status"] != "running" && state["status"] != "stopping" {
						break
					}
					time.Sleep(20 * time.Millisecond)
				}
				t.Fatalf("unexpected state: %+v", state)
				return nil
			}
			started := time.Now()
			final := await(func(s executionObject) bool { return s["summary"] == "holding" && s["rounds"].(float64) >= 19 })
			if final["steps"] != float64(7) || final["observed_after_step"] != final["steps"] || final["frame_seq"] != final["rounds"] || final["samples"] != nil {
				t.Fatal(final)
			}
			t.Logf("observed %.0f frames and %.0f confirmed movements in %s", final["rounds"], final["steps"], time.Since(started))
			programAction(t, server, "update_program", executionObject{"operation_id": "demo", "expected_intent_revision": 1, "intent_revision": 2, "request_id": "pause", "intent": executionObject{"pause": true}}, 200)
			paused := await(func(s executionObject) bool {
				return s["summary"] == "paused" && s["effective_intent_revision"] == float64(2) && s["rounds"].(float64) >= final["rounds"].(float64)+3
			})
			if paused["steps"] != final["steps"] {
				t.Fatal("movement after pause")
			}
			const path = "/api/v1/executions/demo"
			// Device accounting is published asynchronously. Require the full
			// confirmed prefix, allowing the delayed report to catch up.
			field, unused := "local_calls", "remote_calls"
			if remote {
				field, unused = unused, field
			}
			want := paused["rounds"].(float64) + paused["steps"].(float64)
			for deadline := time.Now().Add(2 * time.Second); ; {
				before := executionHTTP(t, server, "GET", path, "device-secret", nil, 200)
				report := before["report"].(executionObject)
				if before["local"] == remote || report[unused] != float64(0) || report["errors"] != float64(0) || time.Now().After(deadline) {
					t.Fatalf("expected %.0f %s: %+v", want, field, report)
				}
				if report[field].(float64) >= want {
					break
				}
				time.Sleep(25 * time.Millisecond)
			}
			executionHTTP(t, server, "DELETE", path, "device-secret", nil, 202)
			stopped := await(func(s executionObject) bool { return s["status"] == "revoked" || s["status"] == "stopped" })
			if stopped["fenced"] != true || stopped["release_confirmed"] != true || stopped["steps"] != final["steps"] {
				t.Fatal(stopped)
			}
		})
	}
}
