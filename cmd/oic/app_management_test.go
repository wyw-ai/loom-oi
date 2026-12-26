package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wyw-ai/loom-oi/internal/oic"
)

func TestAppManagementConsentAndIdentity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "oic.yaml")
	const body = `version: 1
host: {id: test-device}
channel: {id: test-device}
ois:
  url: https://site.invalid
  instance_id: site
  credential_file: channel.key
connections:
  other:
    url: https://other.invalid
    instance_id: other
    channel_id: test-device
    credential_file: another.key
`
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(answer, mode string, flags ...string) error {
		args := []string{"--config", path, "app-management", mode, "--connection", "default"}
		c, err := parse(append(args, flags...))
		if err != nil {
			return err
		}
		var out bytes.Buffer
		err = c.appManagement(strings.NewReader(answer), &out, io.Discard)
		if err == nil && (!json.Valid(out.Bytes()) || strings.Contains(out.String(), "channel.key")) {
			t.Fatal(out.String())
		}
		return err
	}
	for _, flags := range [][]string{
		{"--expect-host", "other", "--publisher", "site"},
		{"--expect-instance", "other", "--publisher", "site"},
		{"--publisher", "site", "--delegate", "../unrelated"},
		{"--publisher", "site", "--workspace-root", filepath.Dir(path)},
		{"--delegate", "test"},
	} {
		if run("yes\n", "enable", flags...) == nil {
			t.Fatalf("accepted %v", flags)
		}
	}
	if run("\n", "enable", "--publisher", "site") == nil {
		t.Fatal("implicit approval")
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != body {
		t.Fatal("changed config without approval")
	}
	dir := t.TempDir()
	if err := run("y\n", "enable", "--publisher", "site", "--expect-host", "test-device", "--expect-instance", "site", "--delegate", "code-mode,bundle:workspace", "--workspace-root", dir); err != nil {
		t.Fatal(err)
	}
	read := func(name string) *oic.AppManagementGrant {
		t.Helper()
		_, profile, err := oic.AppManagementTarget(path, name)
		if err != nil {
			t.Fatal(err)
		}
		if len(profile.Management) != 0 {
			t.Fatal("inherited general OIC management privileges")
		}
		return profile.AppManagement
	}
	grant := read("default")
	if grant == nil || grant.Publisher != "site" || !slices.Equal(grant.Delegate, []string{"code-mode", "bundle:workspace"}) || grant.WorkspaceRoot == "" || read("other") != nil {
		t.Fatal("bad connection grant", grant)
	}
	manifest := filepath.Join(dir, "base.json")
	raw := []byte(`{"version":1,"publisher":"site","packages":[{"kind":"bundle","name":"suite","entry_app":"editor","version":"1.0.0","platform":"linux","arch":"amd64","url":"https://dist.example/suite.zip","sha256":"` + strings.Repeat("a", 64) + `","size_bytes":456}]}`)
	if err := os.WriteFile(manifest, raw, 0600); err != nil {
		t.Fatal(err)
	}
	flags := []string{"--publisher", "site", "--bootstrap-manifest", manifest, "--bootstrap-sha256"}
	if run("y\n", "enable", append(flags, strings.Repeat("b", 64))...) == nil || len(read("default").Bootstrap) != 0 {
		t.Fatal("accepted an unpinned bootstrap manifest")
	}
	if err := run("y\n", "enable", append(flags, fmt.Sprintf("%x", sha256.Sum256(raw)))...); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(manifest); err != nil {
		t.Fatal(err)
	}
	grant = read("default")
	if len(grant.Bootstrap) != 1 || grant.Bootstrap[0].EntryApp != "editor" || read("other") != nil || len(grant.Delegate) != 0 {
		t.Fatal("expected locally pinned snapshot on the selected profile only")
	}
	if err := run("", "disable"); err != nil || read("default") != nil {
		t.Fatal("failed to revoke", err)
	}
}
