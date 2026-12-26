package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestExtendGrantCLIRequiresExplicitReview(t *testing.T) {
	const scope = `{"instance_ref":"inst-example","app":"alpha","host":"desk"}`
	args := []string{"extend-grant", "grant_demo", "--input", scope}
	for _, flags := range [][]string{nil, {"--apply"}, {"--revision", "abc", "--dry-run"}} {
		if _, err := parseCLI(append(args, flags...)); err == nil {
			t.Fatal("ambiguous approval flags")
		}
	}
	t.Setenv("OI_TEST_ADMIN", "admin-test")
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/consumer/grants/grant_demo/extend" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer admin-test" {
			t.Error("unexpected request")
		}
		var data map[string]any
		if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
			t.Error(err)
		}
		if len(data) != 4 || data["instance_ref"] != "inst-example" || data["app"] != "alpha" || data["host"] != "desk" || (calls == 0 && data["dry_run"] != true) || (calls == 1 && data["revision"] != "revision-id") {
			t.Error("unexpected scope", data)
		}
		calls++
		json.NewEncoder(w).Encode(map[string]any{"revision": "revision-id"})
	}))
	defer server.Close()
	file := filepath.Join(t.TempDir(), "ois.yaml")
	if err := os.WriteFile(file, []byte("version: 1\nadmin: {token_env: OI_TEST_ADMIN}\nserver: {listen: '127.0.0.1:25100', public_url: '"+server.URL+"'}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, flags := range [][]string{{"--dry-run"}, {"--revision", "revision-id"}} {
		o, err := parseCLI(append(args, flags...))
		if err != nil {
			t.Fatal(err)
		}
		o.config = file
		var out bytes.Buffer
		if err := o.run(&out); err != nil {
			t.Fatal(err)
		}
		if !json.Valid(out.Bytes()) || bytes.Contains(out.Bytes(), []byte("admin-test")) {
			t.Fatal("invalid reply")
		}
	}
	if calls != 2 {
		t.Fatal("expected preview and approval")
	}
}
