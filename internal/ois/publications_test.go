package ois

import (
	"strings"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// Two approved managers, each using its original bundle and project IDs.
// A deployment alias must not become an implicit grant or leak into the
// Host's internal publication lookup.
func TestManagedServiceAliases(t *testing.T) {
	const (
		manager = "workspace-manager"
		project = manager + "-same"
		second  = "--windows-local"
		windows = "windows-local"
		linux   = "linux-151"
	)
	f := testFixture(t, func(cfg *Config) {
		for id, ch := range cfg.Channels {
			ch.ManagedApps = []string{manager}
			ch.PublishServices = []string{"browser"}
			ch.ManagementCredentialEnv = ch.CredentialEnv
			ch.PublishCredentialEnv = "OIS_TEST_CONSUMER"
			cfg.Channels[id] = ch
		}
	})
	managerInfo := fakeApps(manager)[0]
	managerInfo.Service = &protocol.ServiceDeclaration{Name: manager, Actions: []string{"exec_command"}, AutoPublish: true}
	managerInfo.Metadata = map[string]any{"capabilities": []string{"loom.workspace.manager.v1"}}
	managerInfo.Publications = []protocol.Publication{{
		ID: project, Revision: "v1", Metadata: map[string]any{"manager_service": manager},
		Members: []protocol.PublishedMember{{Name: "read", App: "filesystem", Action: "exec_command"}},
	}}
	ordinary := fakeApps("browser")[0]
	ordinary.Service = &protocol.ServiceDeclaration{Name: "browser", Actions: []string{"exec_command"}, AutoPublish: true}
	denied := fakeApps("private")[0]
	denied.Service = &protocol.ServiceDeclaration{Name: "private", Actions: []string{"exec_command"}, AutoPublish: true}
	apps := []protocol.AppInfo{managerInfo, ordinary, denied, fakeApps("filesystem")[0]}
	a := f.connectWithApps(linux, apps)
	b := f.connectWithApps(windows, apps)
	register := func(c *websocket.Conn, apps []protocol.AppInfo) protocol.Frame {
		t.Helper()
		if err := c.WriteJSON(protocol.Frame{Type: "register", Apps: apps}); err != nil {
			t.Fatal(err)
		}
		ack := readTestFrame(t, c)
		if ack.Type != "registered" {
			t.Fatal(ack)
		}
		return ack
	}
	check := func() {
		t.Helper()
		row := f.must("GET", "/api/v1/services/"+project+second, "secret-admin", nil, 200)
		if row.data["metadata"].(map[string]any)["manager_service"] != manager+second || row.data["host_id"] != windows {
			t.Fatal(row.raw)
		}
		catalog := f.must("GET", "/api/v1/consumer/services", "secret-windows", nil, 200)
		if !strings.Contains(catalog.raw, `"id":"`+manager+second+`"`) || strings.Contains(catalog.raw, `"id":"`+manager+`"`) {
			t.Fatal(catalog.raw)
		}
	}
	check()
	f.must("GET", "/api/v1/services/browser"+second, "secret-admin", nil, 404)
	f.must("GET", "/api/v1/services/private", "secret-admin", nil, 404)
	f.must("GET", "/api/v1/services/private"+second, "secret-admin", nil, 404)
	// Remove the first source and force a new registration while the plain
	// name is free, then bring the first source back in reverse order.
	register(a, nil)
	ack := register(b, apps)
	if ack.PublishedApps[manager] != manager || ack.PublishedApps[project] != manager {
		t.Fatal(ack)
	}
	check()
	register(a, apps)
	check()
	if r := f.must("GET", "/api/v1/services/"+manager, "secret-admin", nil, 200); r.data["host_id"] != linux {
		t.Fatal(r.raw)
	}
	invoke := func(id, revision, token, action, app, local string) {
		t.Helper()
		req := map[string]any{"service": id, "arguments": map[string]any{}, "action": action,
			"expected_source":   Source{Channel: windows, App: app, Action: "exec_command"},
			"expected_revision": revision}
		result := make(chan reply, 1)
		go func() { result <- f.request("POST", "/api/v1/exec", token, req, nil) }()
		frame := readTestFrame(t, b)
		if frame.Type != "invoke" || frame.App != app || frame.Context.VMCPID != local || frame.Context.BindingRevision != revision {
			t.Fatal(frame)
		}
		if err := b.WriteJSON(protocol.ResultFrame(frame.CallID, true)); err != nil {
			t.Fatal(err)
		}
		if r := awaitReply(t, result); r.status != 200 {
			t.Fatal(r.raw)
		}
	}
	invoke(manager+second, "", "secret-windows", "exec_command", manager, manager+second)
	invoke(project+second, "v1", "secret-consumer", "read", "filesystem", project)
}
