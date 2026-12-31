package ois

import (
	"strings"
	"testing"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestDocsScopeAndRevocation(t *testing.T) {
	f := testFixture(t, nil)
	const path = "/api/v1/consumer/docs"
	const bearer = "secret-consumer"
	f.must("POST", path, "invalid", map[string]any{}, 401)
	f.must("POST", path, "", map[string]any{"file": "hidden"}, 400)
	if res := f.request("POST", path, bearer, map[string]any{}, map[string]string{"Loom-Expected-Instance": "replaced"}); res.status != 409 {
		t.Fatal(res.raw)
	}
	platform := f.must("POST", path, "", map[string]any{"query": "OIApp 开发"}, 200)
	emptySession := f.initialize()
	emptyRead := f.mcpRequest(emptySession, rpc(2, "tools/call", map[string]any{"name": "oi_docs", "arguments": map[string]any{"doc": "app-development"}}))
	if !strings.Contains(emptyRead.raw, "app.yaml") {
		t.Fatal(emptyRead.raw)
	}
	if !strings.Contains(platform.raw, "app.yaml") {
		t.Fatal(platform.raw)
	}
	apps := fakeApps("bash")
	apps[0].Documentation = &protocol.Documentation{Documents: []protocol.Document{
		{ID: "manual", Title: "Orientation", Text: "Public-in-instance guide"},
		{ID: "limited", Title: "Restricted", Text: "Restricted body", Actions: []string{"write_stdin"}},
	}}
	f.connectWithApps("linux-151", apps)
	f.connect("windows-local")
	id := testRef("linux-151", "bash")
	index := f.must("GET", "/api/v1/consumer/instances", bearer, nil, 200)
	if strings.Contains(index.raw, "Restricted body") || !strings.Contains(index.raw, "Restricted") {
		t.Fatal(index.raw)
	}
	for _, auth := range []string{"", bearer} {
		q := map[string]any{"app": "bash", "doc": "limited", "target": id, "length": 3}
		res := f.must("POST", path, auth, q, 200)
		if auth == "" {
			if len(res.data["items"].([]any)) != 0 {
				t.Fatal(res.raw)
			}
			continue
		}
		if res.data["cursor"] == nil {
			t.Fatal(res.raw)
		}
		q["cursor"] = res.data["cursor"]
		q["scope"] = []any{}
		f.must("POST", path, auth, q, 409)
		delete(q, "cursor")
		q["scope"] = []any{map[string]any{"instance_ref": id, "actions": []string{}, "visible_actions": []string{"exec_command"}}}
		if got := f.must("POST", path, auth, q, 200); len(got.data["items"].([]any)) != 0 {
			t.Fatal(got.raw)
		}
		delete(q, "length")
		q["doc"] = "_actions"
		if got := f.must("POST", path, auth, q, 200); strings.Contains(got.raw, "write_stdin") || !strings.Contains(got.raw, "exec_command") {
			t.Fatal(got.raw)
		}
		q["scope"] = []any{map[string]any{"instance_ref": id, "actions": []string{}, "static_only": true}}
		delete(q, "doc")
		if got := f.must("POST", path, auth, q, 200); len(got.data["items"].([]any)) != 1 || !strings.Contains(got.raw, "Orientation") {
			t.Fatal(got.raw)
		}
	}
	sess := f.initialize()
	read := f.mcpRequest(sess, rpc(3, "tools/call", map[string]any{"name": "oi_docs", "arguments": map[string]any{"target": id, "doc": "limited"}}))
	if !strings.Contains(read.raw, "Restricted body") {
		t.Fatal(read.raw)
	}
	t.Setenv("OIS_TEST_CONSUMER", "revoked")
	f.must("POST", path, bearer, map[string]any{"target": id, "doc": "limited"}, 401)
	if got := f.mcpRequest(sess, rpc(4, "tools/list", nil)); got.status != 401 {
		t.Fatal(got.raw)
	}
}

func TestDocsProviderIsExplicit(t *testing.T) {
	f := testFixture(t, nil)
	apps := fakeApps("bash")
	apps[0].Actions[0].Name = "docs"
	apps[0].Documentation = &protocol.Documentation{Action: "docs", Title: "Manual"}
	c := f.connectWithApps("linux-151", apps)
	id := testRef("linux-151", "bash")
	const path = "/api/v1/consumer/docs"
	const bearer = "secret-consumer"
	f.must("POST", path, bearer, map[string]any{"query": "Manual"}, 200)
	q := map[string]any{"target": id, "app": "bash", "doc": "docs", "scope": []any{map[string]any{"instance_ref": id, "actions": []string{}}}}
	if res := f.must("POST", path, bearer, q, 200); len(res.data["items"].([]any)) > 0 {
		t.Fatal(res.raw)
	}
	q["scope"] = []any{map[string]any{"instance_ref": id, "actions": []string{"docs"}}}
	done := make(chan reply, 1)
	go func() { done <- f.request("POST", path, bearer, q, nil) }()
	frame := readTestFrame(t, c)
	if len(frame.Input) != 0 || frame.Type != "invoke" {
		t.Fatal(frame)
	}
	if err := c.WriteJSON(protocol.ResultFrame(frame.CallID, map[string]any{"items": []any{map[string]any{"doc": "ref", "target": "different", "app": "spoofed", "title": "Result"}}})); err != nil {
		t.Fatal(err)
	}
	res := <-done
	if res.status != 200 || strings.Contains(res.raw, "spoofed") || !strings.Contains(res.raw, id) {
		t.Fatal(res.raw)
	}
}
