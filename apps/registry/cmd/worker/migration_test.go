package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFrozenIndexIntegrity(t *testing.T) {
	sha := strings.Repeat("a", 64)
	app := release{
		Kind: "app", Publisher: "official", Name: "editor", Version: "1", Platform: "linux", Arch: "amd64", Deprecated: true,
		Manifest: map[string]any{"name": "editor", "version": "1", "platform": "linux", "arch": "amd64"},
		Artifact: artifact{URL: "https://example.org/artifact", Ref: ref{Store: "catalog", FileID: "x", Size: 123, SHA256: sha}},
	}
	child := map[string]any{"name": "editor", "version": "1", "publisher": "official", "sha256": sha}
	bundle := release{
		Kind: "bundle", Publisher: "official", Name: "tools", Version: "1", Platform: "linux", Arch: "amd64",
		Manifest: map[string]any{"name": "tools", "version": "1", "platform": "linux", "arch": "amd64", "packages": []any{child}},
		Artifact: app.Artifact,
	}
	raw, _ := json.Marshal([]release{bundle, app})
	docs, err := snapshot(raw)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(docs)
	if !bytes.Equal(got, raw) {
		t.Fatalf("changed snapshot %s", got)
	}
	for name, invalid := range map[string][]byte{
		"empty": nil, "null": []byte("null"), "truncated": raw[:len(raw)-2],
		"unknown":  bytes.Replace(raw, []byte(`"kind"`), []byte(`"unexpected"`), 1),
		"mismatch": bytes.Replace(raw, []byte(sha), []byte(strings.Repeat("b", 64)), 1),
		"trailing": append(raw, '0'),
	} {
		if _, err := snapshot(invalid); err == nil {
			t.Errorf("accepted %s snapshot", name)
		}
	}
	for _, invalid := range [][]release{{bundle}, {app, app}} {
		data, _ := json.Marshal(invalid)
		if _, err := snapshot(data); err == nil {
			t.Error("accepted dangling or duplicate release")
		}
	}
}

func TestPGRequiresExclusiveSettings(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "registry.dsn")
	if err := os.WriteFile(path, []byte("host=unknown password='sensitive"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, cfg := range []config{
		{Source: "official"},
		{Source: "official", StateDir: dir, PostgresDSNFile: path},
		{Source: "official", PostgresDSNFile: path},
		{Source: "official", PostgresDSNFile: "relative.dsn"},
	} {
		if _, err := open(cfg); err == nil || strings.Contains(err.Error(), "sensitive") {
			t.Fatalf("invalid configuration accepted or leaked %v", err)
		}
	}
	t.Setenv("LOOM_OIC_REPLICA_ID", "first")
	if _, err := open(config{Source: "official", StateDir: dir}); err == nil {
		t.Fatal("replica opened a private index")
	}
}
