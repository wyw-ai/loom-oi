package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func retentionFixture(t *testing.T) (*service, *service, string, string) {
	t.Helper()
	return fixtureWithPolicy(t, &retentionPolicy{Purpose: "work", Seconds: 60, Maximum: 3600})
}

func manager(t *testing.T, s *service) (*service, string) {
	t.Helper()
	grant := &maintenanceGrant{InstanceRef: "inst-custodian", Identity: "operator", SourceInstanceRef: "inst-files", SourceIdentity: "consumer", Prefix: "shots", Actions: maintenanceActions, Cleanup: true}
	m, err := openService(config{Store: s.store, WebDAVURL: s.dav.base.String(), Retention: s.policy, Maintenance: grant})
	if err != nil {
		t.Fatal(err)
	}
	m.clock = s.clock
	return m, namespace(s.store, grant.InstanceRef, grant.Identity)
}
func callAs(t *testing.T, s *service, caller, action string, args any, want string) any {
	t.Helper()
	data, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	result, err := s.call(context.Background(), caller, action, data)
	if err == nil && want != "" || err != nil && classify(err).Code != want {
		t.Fatalf("%s wanted %q, got %+v err %v", action, want, result, err)
	}
	return result
}
func upload(t *testing.T, s *service, ns, k string) receipt {
	t.Helper()
	if err := os.WriteFile(filepath.Join(s.root.Name(), "source"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	r, err := s.put(context.Background(), ns, "source", k)
	if err != nil || r.Rev != 1 || r.Until == "" {
		t.Fatal(r, err)
	}
	return r
}

func TestRetentionRolesPagesExtensionAndExpiredRights(t *testing.T) {
	a, b, _, ns := retentionFixture(t)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	a.clock = func() time.Time { return now }
	b.clock = a.clock
	m, caller := manager(t, a)
	one := upload(t, a, ns, "shots/a")
	two := upload(t, a, ns, "shots/b")
	other := upload(t, a, ns, "shots-private/c")
	query := map[string]any{"before": now.Add(time.Hour), "limit": 1}
	callAs(t, a, ns, "list_expiring", query, "UNKNOWN_ACTION")
	callAs(t, m, ns, "list_expiring", query, "ACCESS_DENIED")
	callAs(t, m, caller, "lookup_file", map[string]any{"store_path": "shots/a"}, "ACCESS_DENIED")
	callAs(t, m, caller, "revoke_read", change{"other", other.Ref, 1}, "ACCESS_DENIED")
	callAs(t, m, caller, "revoke_read", map[string]any{"store_path": "shots", "request_id": "dir"}, "INVALID_ARGUMENT")
	page := callAs(t, m, caller, "list_expiring", query, "").(map[string]any)
	row := page["entries"].([]expiring)[0]
	if !row.Extend || row.Ref != one.Ref || row.Rev != 1 {
		t.Fatal(row)
	}
	query["cursor"] = page["next_cursor"]
	page = callAs(t, m, caller, "list_expiring", query, "").(map[string]any)
	if page["entries"].([]expiring)[0].Ref != two.Ref || page["next_cursor"] != nil {
		t.Fatal(page)
	}
	extend := map[string]any{"file_ref": one.Ref, "expected_revision": 1, "until": now.Add(2 * time.Hour), "request_id": "longer"}
	callAs(t, m, caller, "extend_retention", extend, "RETENTION_DENIED")
	extend["until"] = now.Add(5 * time.Minute)
	op := callAs(t, m, caller, "extend_retention", extend, "").(operation)
	if op.Revision != 2 || op.Result != "extended" {
		t.Fatal(op)
	}
	m, _ = manager(t, b)
	replay := callAs(t, m, caller, "extend_retention", extend, "")
	check := callAs(t, m, caller, "get_operation", map[string]string{"request_id": "longer"}, "")
	if !reflect.DeepEqual(op, check) || !reflect.DeepEqual(replay, check) {
		t.Fatal(op, replay, check)
	}
	extend["until"] = now.Add(6 * time.Minute)
	callAs(t, m, caller, "extend_retention", extend, "CONFLICT")
	callAs(t, m, caller, "list_expiring", query, "STALE_CURSOR")
	callAs(t, m, caller, "revoke_read", change{"stale", one.Ref, 1}, "STALE_REVISION")
	now = now.Add(time.Minute)
	if _, err := b.get(t.Context(), ns, two.Ref, "expired"); err == nil {
		t.Fatal("expired object downloaded with sweeper offline")
	}
	extend["file_ref"], extend["request_id"] = two.Ref, "too-late"
	callAs(t, m, caller, "extend_retention", extend, "NOT_READABLE")
	if done, err := m.sweep(t.Context()); !done || err != nil {
		t.Fatal(done, err)
	}
	if _, err := b.get(t.Context(), ns, one.Ref, "new-deadline"); err != nil {
		t.Fatal(err)
	}
}

func TestWithdrawDuringTransferCleanupRecoveryAndRestore(t *testing.T) {
	a, b, mount, ns := retentionFixture(t)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	a.clock = func() time.Time { return now }
	b.clock = a.clock
	m, caller := manager(t, a)
	one := upload(t, a, ns, "shots/a")
	now = now.Add(30 * time.Second)
	two := upload(t, a, ns, "shots/b")
	b.dav.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		res, err := http.DefaultTransport.RoundTrip(r)
		if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/files/shots/a") {
			op := callAs(t, m, caller, "revoke_read", change{"noread", one.Ref, 1}, "").(operation)
			if op.Result != "revoked" || op.At != now {
				t.Fatal(op)
			}
		}
		return res, err
	})
	if _, err := b.get(t.Context(), ns, one.Ref, "withheld"); err == nil {
		t.Fatal("download published after withdrawal")
	}
	if _, err := os.Stat(filepath.Join(b.root.Name(), "withheld")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if _, err := b.get(t.Context(), ns, two.Ref, "permitted"); err != nil {
		t.Fatal(err)
	}
	checkHidden := func() {
		t.Helper()
		if _, err := a.lookup(t.Context(), ns, one.Path); err == nil {
			t.Fatal("lookup reopened a restricted reference")
		}
		view, err := a.list(t.Context(), ns, "shots", 100, "")
		if err != nil {
			if classify(err).Code == "RETENTION_UNAVAILABLE" {
				return
			}
			t.Fatal(err)
		}
		for _, entry := range view.(map[string]any)["entries"].([]listEntry) {
			if entry.Path == one.Path {
				t.Fatal("restricted title listed")
			}
		}
	}
	checkHidden()
	now = now.Add(31 * time.Second)
	m.dav.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method == "DELETE" && strings.HasSuffix(r.URL.Path, "/files/shots/a") {
			return nil, errors.New("provider offline")
		}
		return http.DefaultTransport.RoundTrip(r)
	})
	if _, err := m.sweep(t.Context()); err == nil {
		t.Fatal("unconfirmed removal reported as cleared")
	}
	page := callAs(t, m, caller, "list_expiring", map[string]any{"before": now}, "").(map[string]any)
	r := page["entries"].([]expiring)[0]
	if r.State != "pending" || r.CleanupID == "" || r.Rev != 2 {
		t.Fatal(r)
	}
	probe := map[string]string{"request_id": r.CleanupID}
	if op := callAs(t, m, caller, "get_operation", probe, "").(operation); op.Result != "pending" {
		t.Fatal(op)
	}
	m, _ = manager(t, a)
	m.dav.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		res, err := http.DefaultTransport.RoundTrip(r)
		if err == nil && r.Method == "DELETE" && strings.HasSuffix(r.URL.Path, "/files/shots/a") {
			res.Body.Close()
			return nil, errors.New("response lost")
		}
		return res, err
	})
	if done, err := m.sweep(t.Context()); !done || err != nil {
		t.Fatal(done, err)
	}
	op := callAs(t, m, caller, "get_operation", probe, "").(operation)
	if op.Result != "original_cleared" || len(op.Pending) != 2 || op.Revision != 2 || op.Proof == "" {
		t.Fatal(op)
	}
	if done, err := m.sweep(t.Context()); done || err != nil {
		t.Fatal(done, err)
	}
	if got := callAs(t, m, caller, "get_operation", probe, ""); !reflect.DeepEqual(got, op) {
		t.Fatal("cleanup replay differed")
	}
	file := filepath.Join(mount, filepath.FromSlash(ns), "files", "shots", "a")
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(mount, filepath.FromSlash(ledgerKey(ns)))
	if err := os.Rename(key, key+".offline"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(-40 * time.Second)
	checkHidden()
	if _, err := a.put(t.Context(), ns, "source", "shots/c"); err == nil || classify(err).Code != "RETENTION_UNAVAILABLE" {
		t.Fatal("lost retention restrictions on a fresh upload", err)
	}
	if _, err := a.lookup(t.Context(), ns, two.Path); err == nil {
		t.Fatal("opened with missing authority")
	}
	if err := os.Rename(key+".offline", key); err != nil {
		t.Fatal(err)
	}
	checkHidden()
	if _, err := a.lookup(t.Context(), ns, two.Path); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupRejectsReplacedBytesAndMismatchedAuthority(t *testing.T) {
	a, _, mount, ns := retentionFixture(t)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	a.clock = func() time.Time { return now }
	m, _ := manager(t, a)
	one := upload(t, a, ns, "shots/a")
	m.policy = &retentionPolicy{Purpose: "different"}
	if _, err := m.sweep(t.Context()); err == nil || classify(err).Code != "RETENTION_UNAVAILABLE" {
		t.Fatal(err)
	}
	m.policy = &retentionPolicy{Purpose: a.policy.Purpose, Seconds: a.policy.Seconds, Maximum: a.policy.Maximum + 1}
	if _, err := m.sweep(t.Context()); err == nil || classify(err).Code != "RETENTION_UNAVAILABLE" {
		t.Fatal("mismatched policy accepted", err)
	}
	m.policy = a.policy
	now = now.Add(time.Minute)
	file := filepath.Join(mount, filepath.FromSlash(ns), "files", filepath.FromSlash(one.Path))
	if err := os.WriteFile(file, []byte("replaced"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.sweep(t.Context()); err == nil || classify(err).Code != "INTEGRITY_ERROR" {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "replaced" {
		t.Fatal("deleted unrelated object", err)
	}
	book, err := m.ledger(t.Context(), ns)
	if err != nil {
		t.Fatal(err)
	}
	id := book.Items[one.Path].CleanupID
	op := book.Operations[id]
	op.Revision++
	book.Operations[id] = op
	if err = m.save(t.Context(), book); err != nil {
		t.Fatal(err)
	}
	if _, err = m.sweep(t.Context()); err == nil || classify(err).Code != "STALE_REVISION" {
		t.Fatal(err)
	}
}
