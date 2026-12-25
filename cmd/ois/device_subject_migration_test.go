package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wyw-ai/loom-oi/internal/servicecmd"
)

const migrationPolicy = `{"issuer_env":"MIGRATION_ISSUER","consumer_env":"MIGRATION_CONSUMER","managed_app":"manager","capability":"group"}`
const migrationState = `{
 "version":3,"instance_id":"ois_test",
 "channels":{"host-a":{"expected_host_id":"host-a","managed_apps":["manager"]},"host-b":{"expected_host_id":"host-b","managed_apps":["manager"]}},
 "host_token_hashes":{"host-a":"hash-a","host-b":"hash-b"},
 "device_enrollments":{
   "host-a":{"subject":"original","policy":` + migrationPolicy + `,"binding":{"instance_ref":"group"},"device_apps":{"app":"approved"}},
   "host-b":{"subject":"original","policy":` + migrationPolicy + `}},
 "host_publications":{
   "group":{"host":"host-a","channel":"host-a","aggregate":true,"enrollment_subject":"original","metadata":{"enrollment_subject":"untrusted"}},
   "app":{"host":"host-a","channel":"host-a","device_app":true,"enrollment_subject":"original"},
   "manager":{"host":"host-a","channel":"host-a","metadata":{"subject":"original"}},
   "peer":{"host":"host-b","channel":"host-b","enrollment_subject":"original"}},
 "bindings":{"group":{"actions":[],"access":{"credential_env":"MIGRATION_CONSUMER"}}},
 "consumer_grants":{"digest":{"id":"grant1","subjects":{"group":{"id":"original"}},"opaque":1234567890123456789}},
 "pending_devices":{"pair":{"HostID":"host-c","invitation":{"subject":"original"}}}
}`
const migrationDevice = `{"host_id":"host-a","from":"original","to":"new/value"}`
const migrationPlan = `{"instance_id":"ois_test","devices":[` + migrationDevice + `]}`

func migrationCLI(t *testing.T, core string) (string, func(...string) (string, error)) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("MIGRATION_ISSUER", "test-issuer")
	t.Setenv("MIGRATION_CONSUMER", "test-consumer")
	path := filepath.Join(dir, "ois.yaml")
	config := "server: {data_file: 'my catalog.json'}\ndevice_invites: " + migrationPolicy + "\n" + core
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		opts, err := parseCLI(append([]string{"--config", path, "migrate-device-subject"}, args...))
		if err != nil {
			return "", err
		}
		var out bytes.Buffer
		err = opts.run(&out)
		return strings.TrimSpace(out.String()), err
	}
	return filepath.Join(dir, "my catalog.json"), run
}

func TestMigrateDeviceSubjectOnlineRequiresPostgres(t *testing.T) {
	if _, err := parseCLI([]string{"start", "--online-postgres"}); err == nil {
		t.Fatal("online migration flag accepted on another command")
	}
	t.Setenv("MIGRATION_FILE", filepath.Join(t.TempDir(), "absent.db"))
	for _, core := range []string{"", "core: {local: true, realm: test, endpoint: ois}", "core: {realm: test, endpoint: ois, database_env: MIGRATION_FILE}"} {
		file, run := migrationCLI(t, core)
		if err := os.WriteFile(file, []byte(migrationState), 0600); err != nil {
			t.Fatal(err)
		}
		for _, mode := range []string{"--dry-run", "--apply"} {
			if _, err := run("--input", migrationPlan, "--online-postgres", mode); err == nil || !strings.Contains(err.Error(), "PostgreSQL") {
				t.Fatalf("expected PostgreSQL validation for %q, got %v", core, err)
			}
		}
		if raw, err := os.ReadFile(file); err != nil || string(raw) != migrationState {
			t.Fatal("online mode touched the local file")
		}
	}
}

func TestMigrateDeviceSubjectFile(t *testing.T) {
	file, run := migrationCLI(t, "")
	dir := filepath.Dir(file)
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	read := func() string {
		t.Helper()
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	for _, change := range [][2]string{
		{"MIGRATION_ISSUER", "OTHER_ISSUER"},
		{"hash-a", ""},
		{`"enrollment_subject":"original"`, `"enrollment_subject":"stale"`},
	} {
		bad := strings.Replace(migrationState, change[0], change[1], 1)
		write(file, bad)
		if _, err := run("--input", migrationPlan, "--apply"); err == nil || read() != bad {
			t.Fatalf("accepted inconsistent state for %s", change[0])
		}
	}
	write(file, migrationState)
	plan := filepath.Join(dir, "plan.json")
	write(plan, migrationPlan)
	args := []string{"--input", "@" + plan}
	for _, mode := range [][]string{nil, {"--apply", "--dry-run"}} {
		if _, err := run(append(args, mode...)...); err == nil {
			t.Fatal("accepted missing or conflicting migration mode")
		}
	}
	lock, err := servicecmd.LockStopped(filepath.Join(dir, ".ois"), false)
	if err != nil {
		t.Fatal(err)
	}
	_, err = run(append(args, "--apply")...)
	lock.Close()
	if err == nil {
		t.Fatal("modified a running deployment")
	}
	for _, invalid := range []string{
		strings.Replace(migrationPlan, "ois_test", "ois_other", 1),
		strings.Replace(migrationPlan, "new/value", " ", 1),
		strings.Replace(migrationPlan, "host-a", "host-c", 1),
		strings.Replace(migrationPlan, "]", ","+migrationDevice+"]", 1),
		strings.Replace(migrationPlan, "]", `,{"host_id":"host-b","from":"stale","to":"new/value"}]`, 1),
	} {
		if _, err := run("--input", invalid, "--apply"); err == nil {
			t.Fatalf("accepted invalid plan %s", invalid)
		}
	}
	if out, err := run(append(args, "--dry-run")...); err != nil || out != `{"changed_hosts":["host-a"],"dry_run":true}` {
		t.Fatalf("dry-run: %s %v", out, err)
	}
	if read() != migrationState {
		t.Fatal("failed plan or dry run persisted")
	}
	if out, err := run(append(args, "--apply")...); err != nil || out != `{"changed_hosts":["host-a"],"dry_run":false}` {
		t.Fatalf("apply: %s %v", out, err)
	}
	got := read()
	checkMigration(t, got)
	if out, err := run(append(args, "--apply")...); err != nil || out != `{"changed_hosts":[],"dry_run":false}` || read() != got {
		t.Fatalf("retry: %s %v", out, err)
	}
}

func checkMigration(t *testing.T, got string) {
	t.Helper()
	decode := func(s string) any {
		d := json.NewDecoder(strings.NewReader(s))
		d.UseNumber()
		var value any
		if err := d.Decode(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	want := strings.Replace(migrationState, `"subject":"original"`, `"subject":"new/value"`, 1)
	want = strings.Replace(want, `"enrollment_subject":"original"`, `"enrollment_subject":"new/value"`, 2)
	if !reflect.DeepEqual(decode(got), decode(want)) {
		t.Fatalf("unexpected migration result: %s", got)
	}
}

func TestMigrateDeviceSubjectSQLite(t *testing.T) {
	file, run := migrationCLI(t, "core: {local: true, realm: test, endpoint: ois}")
	if err := os.WriteFile(file, []byte(migrationState), 0600); err != nil {
		t.Fatal(err)
	}
	dbPath := file + ".core.db"
	apply := func() error {
		_, err := run("--input", migrationPlan, "--apply")
		return err
	}
	if err := apply(); err == nil {
		t.Fatal("fell back to bootstrap file")
	}
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Fatal("created missing database")
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TABLE loom_ois_catalog(ns TEXT PRIMARY KEY,revision INTEGER,body TEXT,cursor_secret TEXT)")
	exec("CREATE TABLE loom_ois_instances(ns TEXT,seen INTEGER)")
	exec("INSERT INTO loom_ois_catalog VALUES('test/ois',7,?,'unchanged')", migrationState)
	exec("INSERT INTO loom_ois_instances VALUES('test/ois',?)", time.Now().UnixMilli())
	if err := apply(); err == nil || !strings.Contains(err.Error(), "replicas") {
		t.Fatalf("live replica: %v", err)
	}
	exec("DELETE FROM loom_ois_instances")
	if _, err := run("--input", migrationPlan, "--dry-run"); err != nil {
		t.Fatal(err)
	}
	read := func(rev int) string {
		t.Helper()
		var raw string
		if err := db.QueryRow("SELECT body FROM loom_ois_catalog WHERE ns='test/ois' AND revision=? AND cursor_secret='unchanged'", rev).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	if read(7) != migrationState {
		t.Fatal("dry run persisted")
	}
	for range 2 {
		if err := apply(); err != nil {
			t.Fatal(err)
		}
		checkMigration(t, read(8))
	}
	if raw, err := os.ReadFile(file); err != nil || string(raw) != migrationState {
		t.Fatal("changed bootstrap file")
	}
}
