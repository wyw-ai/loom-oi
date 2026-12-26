package oic

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestLoopbackWorkerProcess(t *testing.T) {
	if os.Args[len(os.Args)-1] != "pooled-http" {
		return
	}
	rid := os.Getenv("LOOM_OIC_REPLICA_ID")
	in := json.NewDecoder(os.Stdin)
	var frame protocol.Frame
	if rid == "" || in.Decode(&frame) != nil || frame.Type != "start" {
		os.Exit(2)
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		os.Exit(3)
	}
	var offline atomic.Bool
	go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/down":
			offline.Store(true)
		case "/up":
			offline.Store(false)
		case "/health":
			if offline.Load() {
				w.WriteHeader(503)
			}
		case "/stream":
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			fmt.Fprintln(w, "data: hello")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		default:
			io.WriteString(w, rid)
		}
	}))
	json.NewEncoder(os.Stdout).Encode(protocol.Frame{Type: "ready", Protocol: 1, HTTPPort: ln.Addr().(*net.TCPAddr).Port, Handlers: []string{"echo", "echo_exit", "wait", "crash"}})
	for in.Decode(&frame) == nil {
	}
	os.Exit(0)
}

func TestStableHTTPPool(t *testing.T) {
	type obj = map[string]any
	h, config := newDeviceTest(t)
	d := fixtureDefinition(t)
	command := fixtureCommand(t)
	command[1], command[3] = "-test.run=^TestLoopbackWorkerProcess$", "pooled-http"
	d.Runtime = map[string]any{"command": command}
	manifest := filepath.Join(t.TempDir(), "app.yaml")
	writeYAML(t, manifest, d)
	plan := mustLocal(t, h, "plan_install", obj{"source": manifest})
	mustLocal(t, h, "install_app", obj{"plan_id": plan["plan_id"]})
	mustLocal(t, h, "create_instance", obj{"name": "api", "package": "fixture"})
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	policy := obj{"replicas": 3, "max_surge": 1, "drain_timeout": 3, "http_port": port}
	roll := func() {
		t.Helper()
		in := obj{"instance_id": "api", "source": manifest, "policy": policy, "dry_run": true}
		prev := mustLocal(t, h, "rollout_instance", in)
		in["dry_run"], in["sha256"], in["expected_revision"] = false, prev["sha256"], prev["previous_revision"]
		if res := mustLocal(t, h, "rollout_instance", in); res["revision"] != prev["revision"] || res["ready_replicas"] != float64(3) {
			t.Fatal("missing or divergent receipt", res)
		}
	}
	roll()
	client := http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	request := func(p int, path string) string {
		t.Helper()
		res, err := client.Get("http://" + loopback(p) + path)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != 200 {
			t.Fatal("HTTP response", res.Status, err)
		}
		return string(body)
	}
	await := func(want int) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			h.mu.RLock()
			got := 0
			if app := h.apps["api"]; app != nil {
				got = app.pool.ready()
			}
			h.mu.RUnlock()
			if got == want {
				return
			}
		}
		t.Fatal("timed out awaiting healthy count", want)
	}
	h.mu.RLock()
	m := h.apps["api"].pool.members[0]
	h.mu.RUnlock()
	request(m.httpPort, "/down")
	await(2)
	for range 6 {
		if request(port, "/") == m.id {
			t.Fatal("traffic sent to a failed health check")
		}
	}
	request(m.httpPort, "/up")
	await(3)
	old := map[string]bool{}
	for range 3 {
		old[request(port, "/")] = true
	}
	if len(old) != 3 {
		t.Fatal("load not balanced", old)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	r, _ := http.NewRequestWithContext(ctx, "GET", "http://"+loopback(port)+"/stream", nil)
	stream, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	h.mu.RLock()
	last := h.apps["api"].pool.members[2]
	h.mu.RUnlock()
	request(last.httpPort, "/down")
	await(2)
	policy["restart_id"] = "new"
	roll()
	_, _ = io.ReadAll(stream.Body)
	if ctx.Err() != nil {
		t.Fatal("stream did not drain")
	}
	for range 3 {
		if old[request(port, "/")] {
			t.Fatal("old worker after restart")
		}
	}

	if err := h.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	occupied, err := net.Listen("tcp4", loopback(port))
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	h = restoredHost(t, config)
	await(0)
	if h.Status().LastError == "" {
		t.Fatal("startup port collision was hidden")
	}
	occupied.Close()
	await(3)
	if request(port, "/") == "" {
		t.Fatal("initialization was not retried")
	}
}
