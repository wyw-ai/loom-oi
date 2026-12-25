package ois

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestDeviceSubjectMigrationLiveReplicas(t *testing.T) {
	if os.Getenv("LOOM_TEST_POSTGRES_URL") == "" {
		t.Skip("requires PostgreSQL")
	}
	owner, ingress := deviceOperatorReplicas(t)
	invite := ingress.must("POST", invitePath, inviteIssuer, map[string]string{"subject": inviteSubject}, 201).data
	host := invite["host_id"].(string)
	headers := map[string]string{"Loom-Expected-Instance": invite["instance_id"].(string)}
	exchange := "/api/v1/host/pairings/" + invite["pairing_id"].(string) + "/exchange"
	device := owner.must("POST", exchange, "", map[string]any{"poll_token": invite["poll_token"]}, 200).data
	conn := owner.dial(host, host, device["token"].(string))
	if frame := readTestFrame(t, conn); frame.Type != "bound" {
		t.Fatal(frame.Type)
	}
	register := func() {
		t.Helper()
		if err := conn.WriteJSON(protocol.Frame{Type: "register", Host: &protocol.HostInfo{ID: host, Name: "Desk"}}); err != nil {
			t.Fatal(err)
		}
		if frame := readTestFrame(t, conn); frame.Type != "registered" {
			t.Fatal(frame.Type)
		}
	}
	register()
	const next = "tenant:abc/shared"
	check := func(visible, hidden string) {
		t.Helper()
		for _, f := range []*fixture{owner, ingress} {
			for _, subject := range []string{visible, hidden} {
				r := f.request("POST", enrolledDevicesPath, inviteIssuer, map[string]string{"subject": subject}, headers)
				rows, ok := r.data["items"].([]any)
				if r.status != 200 || !ok || subject == hidden && len(rows) != 0 {
					t.Fatalf("invalid device listing: %d, %d items", r.status, len(rows))
				}
				if subject == visible && (len(rows) != 1 || rows[0].(map[string]any)["host"] != host || rows[0].(map[string]any)["online"] != true) {
					t.Fatal("expected one connected device")
				}
			}
		}
	}
	check(inviteSubject, next)
	plan, err := json.Marshal(map[string]any{"instance_id": invite["instance_id"], "devices": []map[string]string{
		{"host_id": host, "from": inviteSubject, "to": next},
	}})
	if err != nil {
		t.Fatal(err)
	}
	store := owner.s.native.store
	revision := func() int64 {
		t.Helper()
		var rev int64
		if err := store.DB.QueryRow("SELECT revision FROM loom_ois_catalog WHERE ns=$1", store.Namespace).Scan(&rev); err != nil {
			t.Fatal(err)
		}
		return rev
	}
	before := revision()
	cfg := owner.s.cfg
	if _, err := MigrateDeviceSubjects(cfg, plan, DeviceSubjectMigrationOptions{}); err == nil || !strings.Contains(err.Error(), "replicas") {
		t.Fatal("offline mode did not reject active replicas", err)
	}
	online := DeviceSubjectMigrationOptions{OnlinePostgres: true}
	tx, err := store.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec("SELECT revision FROM loom_ois_catalog WHERE ns=$1 FOR UPDATE", store.Namespace); err != nil {
		t.Fatal(err)
	}
	if _, err := MigrateDeviceSubjects(cfg, plan, online); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("busy catalog: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if ids, err := MigrateDeviceSubjects(cfg, plan, DeviceSubjectMigrationOptions{DryRun: true, OnlinePostgres: true}); err != nil || !slices.Equal(ids, []string{host}) || revision() != before {
		t.Fatalf("failed dry run: %v %v", ids, err)
	}
	check(inviteSubject, next)
	if ids, err := MigrateDeviceSubjects(cfg, plan, online); err != nil || !slices.Equal(ids, []string{host}) || revision() != before+1 {
		t.Fatalf("failed online update: %v %v", ids, err)
	}
	check(next, inviteSubject)
	if ids, err := MigrateDeviceSubjects(cfg, plan, online); err != nil || len(ids) != 0 || revision() != before+1 {
		t.Fatalf("failed repeat: %v %v", ids, err)
	}
	// The original socket must be able to publish again under the new subject.
	register()
	check(next, inviteSubject)
}
