package main

import (
	"strings"
	"testing"
)

func TestRegistryPinsUseExactPlatformAndDigest(t *testing.T) {
	sha := strings.Repeat("a", 64)
	app := release{Kind: "app", Publisher: "lab", Name: "files", Version: "1", Platform: "linux", Arch: "amd64", Artifact: artifact{Ref: ref{SHA256: sha, Size: 123}}}
	pin := map[string]any{"name": app.Name, "publisher": app.Publisher, "version": app.Version, "sha256": sha}
	bundle := release{Kind: "bundle", Publisher: "lab", Name: "kit", Version: "2", Platform: app.Platform, Arch: app.Arch, Manifest: map[string]any{"packages": []any{pin}}}
	lookup := func(key string) (release, bool, error) { return app, key == app.key(), nil }
	if err := validatePins(bundle, lookup, false); err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{"arch": "arm64", "platform": "windows", "sha256": strings.Repeat("b", 64)} {
		prev, had := pin[key]
		pin[key] = value
		if err := validatePins(bundle, lookup, false); err == nil {
			t.Fatalf("accepted conflicting %s", key)
		}
		if had {
			pin[key] = prev
		} else {
			delete(pin, key)
		}
	}
	app.Deprecated = true
	if err := validatePins(bundle, lookup, false); err == nil {
		t.Fatal("accepted deprecated dependency for new release")
	}
	if err := validatePins(bundle, lookup, true); err != nil {
		t.Fatal("historical member lock lost", err)
	}
	c := catalog{cfg: config{Source: "local"}}
	result, err := c.repeat(app, app)
	if err != nil {
		t.Fatal(err)
	}
	receipt := result.(map[string]any)
	for key, want := range map[string]any{"source": "local", "size_bytes": int64(123), "sha256": sha, "kind": "app", "deprecated": true, "platform": app.Platform, "arch": app.Arch, "publisher": app.Publisher, "version": "1", "name": app.Name} {
		if receipt[key] != want {
			t.Fatalf("%s in receipt: got %v, want %v", key, receipt[key], want)
		}
	}
}
