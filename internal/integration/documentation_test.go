package integration

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/wyw-ai/loom-oi/internal/oic"
	"github.com/wyw-ai/loom-oi/internal/ois"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// Read the actual shipped code blocks before the host is connected, then
// load them unmodified. A stale example should break the same way for CI
// and for an independent consumer.
func TestDocumentationExamples(t *testing.T) {
	python, err := exec.LookPath("python")
	if err != nil {
		t.Skip("guide requires Python 3")
	}
	const auth = "local-doc-reader"
	t.Setenv("DOC_REDIS", "redis://"+miniredis.RunT(t).Addr())
	t.Setenv("DOC_APP", auth)
	t.Setenv("DOC_HOST", "docs-host")
	root := t.TempDir()
	write := func(name string, body []byte) string {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	source := localRef("sample", "wechat")
	s, err := ois.New(write("ois.yaml", []byte(`version: 1
server: {listen: "127.0.0.1:0", request_timeout_ms: 6000}
core: {realm: `+protocol.ID("docs_")+`, endpoint: ois, redis_url_env: DOC_REDIS}
channels:
 sample:
  expected_host_id: sample
  credential_env: DOC_HOST
  app_consumers:
   receiver: {credential_env: DOC_APP, instances: [`+source+`]}
instance_grants:
 - {channel: sample, app: wechat, actions: [publish], events: [incoming], access: {credential_env: DOC_APP}}
 - {channel: sample, app: hello, actions: [ping], access: {credential_env: DOC_APP}}
 - {channel: sample, app: receiver, actions: [listen], access: {credential_env: DOC_APP}}
`)))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	inbox := filepath.Join(root, "inbox.sqlite")
	data, _ := json.Marshal(map[string]any{"version": 1, "host": map[string]string{"id": "sample"}, "channel": map[string]string{"id": "sample"}, "ois": map[string]string{"url": srv.URL, "credential_env": "DOC_HOST"}, "app_config": map[string]any{"receiver": map[string]string{"inbox": inbox}}})
	host, err := oic.New(write("oic.yaml", data))
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close(context.Background())
	trial := deviceTrial{t: t, server: srv, host: host}
	for _, doc := range []string{"app-development", "events"} {
		page := trial.post("/api/v1/consumer/docs", auth, map[string]any{"app": "oi", "doc": doc})
		item := page["items"].([]any)[0].(map[string]any)
		text := item["text"].(string)
		for suffix, language := range map[string]string{"app.yaml": "yaml", "worker.py": "python"} {
			_, body, ok := strings.Cut(text, "```"+language+"\n")
			if !ok {
				t.Fatalf("missing %s block in %s", language, doc)
			}
			content, _, ok := strings.Cut(body, "```")
			if !ok {
				t.Fatal("truncated code block")
			}
			write(doc+"/"+suffix, []byte(content))
		}
		if _, err := host.Load(filepath.Join(root, doc, "app.yaml")); err != nil {
			t.Fatal(err)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sender, _ := json.Marshal(map[string]any{"version": 2, "app": map[string]string{"code": "wechat"},
		"runtime": map[string]any{"command": []string{exe, "-test.run=^TestEventWorkerProcess$", "--", "event-worker", "wechat", "unused"}},
		"events":  map[string]any{"incoming": map[string]any{"payload_schema": map[string]string{"type": "object"}}},
		"actions": map[string]any{"publish": map[string]any{"description": "sample", "input_schema": map[string]string{"type": "object"}}}})
	if _, err := host.Load(write("sender/app.yaml", sender)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- host.Run(ctx) }()
	defer func() { cancel(); <-done }()
	for _, name := range []string{"hello", "wechat", "receiver"} {
		trial.waitFor(name)
	}
	call := func(app, action string, args map[string]string) map[string]any {
		res := trial.post("/api/v1/exec", auth, map[string]any{"instance_ref": localRef("sample", app), "expected_source": protocol.Source{Channel: "sample", App: app, Action: action}, "action": action, "arguments": args})
		result, ok := res["result"].(map[string]any)
		if !ok {
			t.Fatalf("%s: %v", action, res)
		}
		return result
	}
	if call("hello", "ping", map[string]string{"name": "小林"})["message"] != "Hello 小林" {
		t.Fatal("unexpected greeting")
	}
	if call("receiver", "listen", map[string]string{"source": source, "event": "incoming"})["subscription_id"] == nil {
		t.Fatal("not subscribed")
	}
	call("wechat", "publish", map[string]string{"id": "sample-event"})
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); {
		out, err := exec.Command(python, "-c", "import sqlite3,sys;print(sqlite3.connect(sys.argv[1]).execute('select payload from inbox').fetchall())", inbox).CombinedOutput()
		if err == nil && strings.Contains(string(out), "817") {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("subscription acknowledged but sample payload not saved")
}
