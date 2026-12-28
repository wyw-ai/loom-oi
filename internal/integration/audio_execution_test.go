package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

type soundTrial struct {
	dir, db    string
	controller *httptest.Server
}

// Only synthetic WAVs enter this local, analysis-only vault.
const generateSounds = `
import json, math, sys
from array import array
from signals import Audio
from store import Vault, owner
vault = Vault(sys.argv[1])
def clip(notes, gaps=()):
    pcm = array("h")
    for hz in notes:
        pcm.extend(int(11000 * math.sin(2 * math.pi * hz * i / 16000)) for i in range(1920))
    return vault.ingest(owner(sys.argv[2], sys.argv[3]), Audio(16000,pcm).wav(),
                        120, ["analyze"], gaps)
print(json.dumps([clip((1000,600)), clip((600,1000), [[60,120]]),
                  clip((0,0)), clip((600,980)), clip((600,1000))]))
`

// Executed by the real Code Mode worker. No clip identities, file names,
// expected answers or raw waveforms are exposed to the decision program.
const recognizeStop = `
if #input.gaps ~= 0 or #input.observations ~= 1 then return {stop=false} end
local p = input.observations[1].periodic_hz
if not p or #p ~= 4 then return {stop=false} end
for i, target in ipairs({600,600,1000,1000}) do
    if p[i].at_ms ~= (i-1)*60 or type(p[i].hz) ~= "number" or math.abs(p[i].hz-target) > 10 then
        return {stop=false}
    end
end
return {stop=true}
`

func (a soundTrial) clips(t *testing.T, python, ref string) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, "-B", "-c", generateSounds, a.db, ref, "consumer:"+ref+":OI_EXEC_APP")
	cmd.Dir, cmd.Stderr = a.dir, os.Stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var refs []string
	if err = json.Unmarshal(out, &refs); err != nil || len(refs) != 5 {
		t.Fatalf("invalid audio fixtures: %v", err)
	}
	return refs
}

func TestExecutionAudioInterrupt(t *testing.T) {
	code, device, python := os.Getenv("LOOM_TEST_CODE_MODE"), os.Getenv("LOOM_TEST_COMPUTER_USE"), os.Getenv("LOOM_TEST_MEDIA_PYTHON")
	if code == "" || device == "" || python == "" {
		t.Skip("set LOOM_TEST_CODE_MODE, LOOM_TEST_COMPUTER_USE, LOOM_TEST_MEDIA_PYTHON")
	}
	dir, err := filepath.Abs("../../../loom-oi-apps/apps/media-use")
	if err != nil {
		t.Fatal(err)
	}
	for _, topology := range []struct {
		name          string
		remote, split bool
	}{{"same-OIC", false, false}, {"two-OIC", true, false}, {"two-OIC-two-OIS", true, true}} {
		t.Run(topology.name, func(t *testing.T) {
			remote := topology.remote
			audio := soundTrial{dir: dir, db: filepath.Join(t.TempDir(), "audio.sqlite")}
			channel := "origin"
			if remote {
				channel = "target"
			}
			commands := map[string][]string{"code-mode": {code}, "computer-use": {device},
				"media-use": {python, "-B", filepath.Join(dir, "worker.py")}}
			deviceServer := runExecutionApps(t, remote, topology.split, commands, false, "sandbox", nil, &audio)
			// Submit media where the vault is attached. The controller issues
			// the stop on its own OIS and must still reach the remote device.
			srv := audio.controller
			args := executionObject{"operation_id": "demo"}
			// Resolve and bind once, outside the timed loop. Re-listing every
			// action on every poll would also load the shared replica catalog.
			controller := deviceTrial{server: srv, t: t}.instance("device-secret", "origin", "code-mode")
			program := func(action string, fields executionObject, status int) executionObject {
				t.Helper()
				res := executionHTTP(t, srv, "POST", "/api/v1/exec", "device-secret", boundInput(controller, action, fields), status)
				result, _ := res["result"].(executionObject)
				return result
			}
			state := func() executionObject { return program("get_program_state", args, 200) }
			deviceState := func() executionObject {
				return executionHTTP(t, deviceServer, "GET", "/api/v1/executions/demo", "device-secret", nil, 200)
			}
			media := deviceTrial{server: deviceServer, t: t}.instance("device-secret", channel, "media-use")
			clips := audio.clips(t, python, media["id"].(string))
			measure := func(action string, fields executionObject) executionObject {
				return executionHTTP(t, deviceServer, "POST", "/api/v1/exec", "device-secret", boundInput(media, action, fields), 200)["result"].(executionObject)
			}
			nextStep := func() float64 {
				t.Helper()
				before := state()["steps"].(float64)
				for until := time.Now().Add(time.Second); time.Now().Before(until); {
					v := state()
					if v["status"] != "running" {
						t.Fatal("premature stop", v)
					}
					if n := v["steps"].(float64); n > before {
						return n
					}
					time.Sleep(3 * time.Millisecond)
				}
				t.Fatal("no new movement")
				return 0
			}
			var steps float64
			var submitted, decision, confirmed time.Time
			var receipt executionObject
			for i, ref := range clips {
				steps = nextStep()
				submitted = time.Now()
				receipt = measure("detect_sound", executionObject{"audio": ref, "request_id": fmt.Sprintf("clip-%d", i), "question": "pitch"})
				inputs, _ := receipt["inputs"].([]any)
				if len(inputs) != 1 || inputs[0].(executionObject)["ref"] != ref ||
					receipt["method"] != "detect_sound" || receipt["state"] != "succeeded" {
					t.Fatal("audio receipt did not identify the submitted clip")
				}
				analysis := receipt["result"].(executionObject)
				verdict := program("execute", executionObject{"code": recognizeStop,
					"input": executionObject{"observations": analysis["observations"], "gaps": analysis["gaps"]}}, 200)
				decision = time.Now()
				if verdict["stop"] == true {
					program("stop_program", args, 200)
				}
				if verdict["stop"] != (i == len(clips)-1) {
					t.Fatalf("unexpected decision %v for measured data %v", verdict, analysis)
				}
				t.Logf("step %.0f checked=%v gaps=%v change=%v stop=%v", steps, analysis["checked"], analysis["gaps"], analysis["changes"], verdict["stop"])
			}
			var terminal executionObject
			for deadline := decision.Add(time.Second); ; {
				terminal = state()
				if terminal["fenced"] == true && terminal["release_confirmed"] == true {
					confirmed = time.Now()
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("no verified release: %v", terminal)
				}
				time.Sleep(3 * time.Millisecond)
			}
			// The grant cancellation and the explicit stop share the same fence.
			// Either can reach the device first.
			if terminal["held_at_stop"] != true || terminal["device_steps"] != steps || terminal["steps"] != steps ||
				terminal["key_steps"] != steps || (terminal["status"] != "stopped" && terminal["status"] != "revoked") {
				t.Fatalf("expected an in-hold interruption at %.0f: %v", steps, terminal)
			}
			release := time.Duration(terminal["release_latency_ns"].(float64))
			held := time.Duration(terminal["released_at_ms"].(float64)-terminal["sent_at_ms"].(float64)) * time.Millisecond
			if held < 0 || held >= 100*time.Millisecond || release < 0 || release >= 100*time.Millisecond {
				t.Fatalf("timed release instead of intervention: %v", terminal)
			}
			t.Logf("analysis + Lua %s, decision to confirmed release %s, submitted to confirmed release %s, key held %s, device release %s",
				decision.Sub(submitted), confirmed.Sub(decision), confirmed.Sub(submitted), held, release)
			if !reflect.DeepEqual(receipt, measure("get_operation", executionObject{"request_id": receipt["request_id"]})) {
				t.Fatal("media operation receipt changed")
			}
			program("update_program", executionObject{"operation_id": "demo", "expected_intent_revision": 1,
				"intent_revision": 2, "request_id": "late", "intent": executionObject{}}, 403)
			// Wait longer than three intervals and compare independently reported
			// device steps against the controller's original confirmed prefix.
			time.Sleep(400 * time.Millisecond)
			report := deviceState()
			used, unused := "local_calls", "remote_calls"
			if remote {
				used, unused = unused, used
			}
			counts := report["report"].(executionObject)
			if counts[used].(float64) < steps*2 || counts[unused] != float64(0) || counts["errors"] != float64(0) {
				t.Fatalf("incomplete device routing evidence: %v", counts)
			}
			if report["local"] == remote || report["active"] != false || report["device_steps"] != steps ||
				report["fenced"] != true || report["release_confirmed"] != true || state()["steps"] != steps {
				t.Fatalf("device or controller advanced after release: %v", report)
			}
		})
	}
}
