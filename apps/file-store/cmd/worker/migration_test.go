package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExplicitMigrationKeepsExistingReferencesAndRejectsDowngrade(t *testing.T) {
	original, basic, mount, ns := fixture(t)
	ctx := t.Context()
	cfg := config{Root: t.TempDir(), WebDAVURL: original.dav.base.String(), Store: original.store,
		Retention: &retentionPolicy{Purpose: "work", Seconds: 600, Maximum: 3600}}
	managed, err := openService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer managed.root.Close()

	// Set up files through the ordinary four-action configuration.
	plan := migration{Config: cfg, InstanceRef: "inst-files", Identity: "consumer"}
	metadata := map[string][]byte{}
	for _, name := range []string{"shots/a", "nested/old/b"} {
		if err := os.WriteFile(filepath.Join(original.root.Name(), "src"), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
		item, err := original.put(ctx, ns, "src", name)
		if err != nil || item.Rev != 0 || item.Until != "" {
			t.Fatal(item, err)
		}
		got, err := basic.lookup(ctx, ns, name)
		if err != nil || got != item {
			t.Fatal(got, err)
		}
		if _, err = basic.get(ctx, ns, item.Ref, name); err != nil {
			t.Fatal(err)
		}
		plan.Files = append(plan.Files, item.Ref)
		meta := filepath.Join(mount, filepath.FromSlash(ns), "meta", filepath.FromSlash(name))
		metadata[meta], err = os.ReadFile(meta)
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := managed.lookup(ctx, ns, "shots/a"); err == nil || classify(err).Code != "MIGRATION_REQUIRED" {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.Root, "new"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := managed.put(ctx, ns, "new", "another"); err == nil || classify(err).Code != "MIGRATION_REQUIRED" {
		t.Fatal(err)
	}
	try := func(m migration, want string) {
		t.Helper()
		data, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		var output bytes.Buffer
		err = run([]string{"migrate-retention"}, bytes.NewReader(data), &output)
		if (err == nil && want != "") || (err != nil && classify(err).Code != want) {
			t.Fatalf("migration: wanted %q got %v, %s", want, err, output.String())
		}
		if err == nil && !strings.Contains(output.String(), `"registered":2`) {
			t.Fatal(output.String())
		}
	}
	partial := plan
	partial.Files = plan.Files[:1]
	try(partial, "MIGRATION_REQUIRED")
	foreign := plan
	foreign.InstanceRef = "inst-unrelated"
	try(foreign, "ACCESS_DENIED")
	target := filepath.Join(mount, filepath.FromSlash(ns), "files", "shots", "a")
	if err := os.WriteFile(target, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	try(plan, "INTEGRITY_ERROR")
	if err := os.WriteFile(target, []byte("shots/a"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(mount, filepath.FromSlash(ledgerKey(ns)))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed migration published a ledger: %v", err)
	}
	if _, err := basic.lookup(ctx, ns, "shots/a"); err != nil {
		t.Fatal(err)
	}
	try(plan, "")
	for path, want := range metadata {
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
			t.Fatal("original metadata changed", path, err)
		}
	}
	for _, ref := range plan.Files {
		key := strings.TrimPrefix(ref.ID, ns+"/")
		r, err := managed.lookup(ctx, ns, key)
		if err != nil || r.Ref != ref || r.Rev != 1 || r.Until == "" {
			t.Fatal(r, err)
		}
		if _, err := managed.get(ctx, ns, ref, key); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(filepath.Join(cfg.Root, filepath.FromSlash(key))); err != nil || string(got) != key {
			t.Fatal("readback differs", err)
		}
	}
	m, caller := manager(t, managed)
	callAs(t, m, caller, "revoke_read", change{"closed", plan.Files[0], 1}, "")
	before, err := managed.dav.read(ctx, ledgerKey(ns), ledgerLimit)
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(mount, filepath.FromSlash(ns), ".oi-retention-bound")
	if err := os.Rename(marker, marker+".offline"); err != nil {
		t.Fatal(err)
	}
	m.clock = func() time.Time { return time.Now().Add(time.Hour) }
	if done, err := m.sweep(ctx); done || err == nil || classify(err).Code != "CLEANUP_UNSAFE" {
		t.Fatal(done, err)
	}
	try(plan, "")
	if _, err := os.Stat(marker); err != nil {
		t.Fatal(err)
	}
	after, err := managed.dav.read(ctx, ledgerKey(ns), ledgerLimit)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("replayed migration rewrote ledger", err)
	}
	try(partial, "ALREADY_EXISTS")
	if _, err := managed.lookup(ctx, ns, "shots/a"); err == nil {
		t.Fatal("replay revived a withdrawal")
	}
	if _, err := basic.get(ctx, ns, plan.Files[0], "downgrade"); err == nil || classify(err).Code != "RETENTION_UNAVAILABLE" {
		t.Fatal(err)
	}
	if _, err := basic.list(ctx, ns, ".", 100, ""); err == nil {
		t.Fatal("unconfigured worker listed bound files")
	}
	if _, err := original.put(ctx, ns, "src", "another"); err == nil {
		t.Fatal("unconfigured worker bypassed retention on write")
	}
	if _, err := managed.lookup(ctx, ns, "nested/old/b"); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupRequiresVerifiedConditionalDelete(t *testing.T) {
	for _, mode := range []string{"missing", "weak", "wildcard", "multiple", "ignored", "changed"} {
		t.Run(mode, func(t *testing.T) {
			s, _, mount, ns := retentionFixture(t)
			item := upload(t, s, ns, "shots/a")
			m, _ := manager(t, s)
			m.clock = func() time.Time { return time.Now().Add(2 * time.Minute) }
			file := filepath.Join(mount, filepath.FromSlash(ns), "files", "shots", "a")
			want := "original"
			m.dav.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
				isTarget := strings.HasSuffix(r.URL.Path, "/files/shots/a")
				if r.Method == "DELETE" && isTarget {
					if mode != "changed" || !strongETag.MatchString(r.Header.Get("If-Match")) {
						t.Fatal("unsafe deletion", mode)
					}
					want = "another file"
					if err := os.WriteFile(file, []byte(want), 0600); err != nil {
						t.Fatal(err)
					}
				}
				if mode == "ignored" && r.Method == "DELETE" && strings.Contains(r.URL.Path, "/files/") {
					r = r.Clone(r.Context())
					r.Header.Del("If-Match")
				}
				res, err := http.DefaultTransport.RoundTrip(r)
				if err == nil && isTarget && r.Method == "GET" {
					switch mode {
					case "missing":
						res.Header.Del("ETag")
					case "weak":
						res.Header.Set("ETag", `W/"weak"`)
					case "wildcard":
						res.Header.Set("ETag", "*")
					case "multiple":
						res.Header.Add("ETag", `"second"`)
					}
				}
				return res, err
			})
			if done, err := m.sweep(t.Context()); done || err == nil || classify(err).Code != "CLEANUP_UNSAFE" {
				t.Fatal(done, err)
			}
			if got, err := os.ReadFile(file); err != nil || string(got) != want {
				t.Fatal("unverified object removed", err)
			}
			book, err := m.ledger(t.Context(), ns)
			if err != nil {
				t.Fatal(err)
			}
			r := book.Items[item.Path]
			if r.Cleared || book.Operations[r.CleanupID].Result != "pending" {
				t.Fatal(r)
			}
		})
	}
}

func TestRetentionPolicyAndInstanceGrants(t *testing.T) {
	a, _, _, ns := retentionFixture(t)
	m, caller := manager(t, a)
	for _, tc := range []struct {
		args  []string
		grant *maintenanceGrant
	}{
		{nil, m.grant}, {[]string{"maintenance"}, nil},
	} {
		cfg := config{Store: a.store, WebDAVURL: a.dav.base.String(), Retention: a.policy, Maintenance: tc.grant}
		if tc.grant == nil {
			cfg.Root = t.TempDir()
		}
		start, _ := json.Marshal(map[string]any{"type": "start", "protocol": 1, "config": cfg})
		var out bytes.Buffer
		if err := run(tc.args, bytes.NewReader(start), &out); err == nil || out.Len() != 0 {
			t.Fatal("wrong manifest accepted", err)
		}
	}
	g := *m.grant
	if err := (config{Maintenance: &g}).validatePolicy(); err == nil {
		t.Fatal("missing policy accepted")
	}
	if err := (config{Retention: &retentionPolicy{}}).validatePolicy(); err == nil {
		t.Fatal("empty policy accepted")
	}
	g.InstanceRef = g.SourceInstanceRef
	if err := (config{Maintenance: &g, Retention: a.policy}).validatePolicy(); err == nil {
		t.Fatal("maintenance on source accepted")
	}
	if err := decode([]byte(`{"maintenance":{"service":"custodian","source_service":"work"}}`), &config{}); err == nil {
		t.Fatal("old grant fields accepted")
	}
	file := upload(t, a, ns, "shots/a")
	query := map[string]any{"before": time.Now().Add(time.Hour)}
	for _, foreign := range []string{namespace(a.store, "inst-other", m.grant.Identity), namespace(a.store, m.grant.InstanceRef, "other")} {
		callAs(t, m, foreign, "list_expiring", query, "ACCESS_DENIED")
	}
	m.grant.Actions = []string{"list_expiring"}
	m.grant.Cleanup = false
	callAs(t, m, caller, "revoke_read", change{"closed", file.Ref, 1}, "ACCESS_DENIED")
	if _, err := m.sweep(t.Context()); err == nil {
		t.Fatal("ungranted sweep allowed")
	}
}
