package ois

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

const workspaceCatalogPath = "/api/v1/consumer/services"

func managedApps(project, root string, skills bool) []protocol.AppInfo {
	var out []protocol.AppInfo
	for _, role := range []string{"files", "terminal", "skills"} {
		if role == "skills" && !skills {
			continue
		}
		app := protocol.AppInfo{
			App: role + "-" + project, Ready: true,
			Workspace: &protocol.WorkspaceRole{Role: role, Project: project, RootID: secretDigest(root)},
		}
		for _, name := range workspaceActions[role] {
			app.Actions = append(app.Actions, protocol.ActionInfo{Name: name, Ready: true, InputSchema: map[string]any{"type": "object"}})
		}
		out = append(out, app)
	}
	return out
}

func updateApps(t *testing.T, ch *websocket.Conn, apps []protocol.AppInfo) {
	t.Helper()
	if err := ch.WriteJSON(protocol.Frame{Type: "register", Apps: apps}); err != nil {
		t.Fatal(err)
	}
	if frame := readTestFrame(t, ch); frame.Type != "registered" {
		t.Fatal(frame)
	}
}

func managedProfiles(t *testing.T, f *fixture, key string) []workspaceProfile {
	t.Helper()
	resp := f.must("GET", workspaceCatalogPath, key, nil, 200)
	var catalog struct {
		Services []struct {
			ID         string             `json:"id"`
			Workspaces []workspaceProfile `json:"workspaces"`
			Actions    []map[string]any   `json:"actions"`
		} `json:"services"`
	}
	if err := json.Unmarshal([]byte(resp.raw), &catalog); err != nil {
		t.Fatal(err)
	}
	var all []workspaceProfile
	for _, row := range catalog.Services {
		if row.Workspaces == nil {
			continue
		}
		names := map[string]bool{}
		for _, p := range row.Workspaces {
			if p.Ref == "" || p.Host == "" || p.Channel == "" || p.Revision == "" || len(p.Members) < 9 {
				t.Fatal(resp.raw)
			}
			for _, name := range p.Members {
				if names[name] {
					t.Fatal("duplicate member")
				}
				names[name] = true
			}
		}
		if len(names) != len(row.Actions) {
			t.Fatal("catalog contains stale or unbound actions", row.ID)
		}
		for _, a := range row.Actions {
			if !names[a["name"].(string)] {
				t.Fatal(a)
			}
		}
		all = append(all, row.Workspaces...)
	}
	return all
}

func managedFixture(t *testing.T) *fixture {
	t.Setenv("OIS_TEST_WORKSPACES", "workspace-secret")
	return testFixture(t, func(c *Config) { c.Workspaces.CredentialEnv = "OIS_TEST_WORKSPACES" })
}

func TestWorkspaceHostProject(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ois.yaml")
	load := func(mapping string) (Config, error) {
		t.Helper()
		if err := os.WriteFile(path, []byte("workspaces:\n  host_projects: {"+mapping+"}\n"), 0600); err != nil {
			t.Fatal(err)
		}
		return loadConfig(path)
	}
	for _, mapping := range []string{"bad/host: default", "host: ''", "host: bad/path", "host: " + strings.Repeat("x", 65)} {
		if _, err := load(mapping); err == nil || !strings.Contains(err.Error(), "workspaces.host_projects") {
			t.Fatalf("invalid mapping %q: %v", mapping, err)
		}
	}
	cfg, err := load("canfuu-windows: default")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("OIS_TEST_WORKSPACES", "workspace-secret")
	f := testFixture(t, func(c *Config) {
		c.Workspaces.HostProjects = cfg.Workspaces.HostProjects
		c.Workspaces.CredentialEnv = "OIS_TEST_WORKSPACES"
	})
	f.must("PUT", "/api/v1/channels/canfuu-windows", "secret-admin", Channel{ExpectedHostID: "canfuu-windows", CredentialEnv: "OIS_TEST_LINUX"}, 201)
	apps := managedApps("default", "root-A", false)
	ch := f.connectWithApps("canfuu-windows", apps)
	if got := managedProfiles(t, f, "workspace-secret"); len(got) != 1 || got[0].Ref != "canfuu-windows" {
		t.Fatal(got)
	}
	updateApps(t, ch, append(apps, managedApps("notes", "root-B", true)...))
	f.connectWithApps("linux-151", managedApps("default", "root-C", false))
	refs := map[string]bool{}
	for _, p := range managedProfiles(t, f, "workspace-secret") {
		refs[p.Ref] = true
	}
	if len(refs) != 3 || !refs["canfuu-windows"] || !refs["canfuu-windows.notes"] || !refs["linux-151.default"] {
		t.Fatal(refs)
	}
}

func TestManagedWorkspaceRegistrationRefreshAndExecution(t *testing.T) {
	f := managedFixture(t)
	const token = "workspace-secret"
	const service = "ra-workspace-linux-151"
	if got := managedProfiles(t, f, token); len(got) != 0 {
		t.Fatal(got)
	}
	a := managedApps("one", "root-A", false)
	ch := f.connectWithApps("linux-151", a)
	first := managedProfiles(t, f, token)
	if len(first) != 1 || first[0].Ref != "linux-151.one" || len(first[0].Members) != 9 {
		t.Fatal(first)
	}
	old := first[0]
	if got := f.must("GET", workspaceCatalogPath, token, nil, 200); !strings.Contains(got.raw, "SKILLS_UNAVAILABLE") || strings.Contains(got.raw, "workbench") || strings.Contains(got.raw, "OIS_TEST_") {
		t.Fatal(got.raw)
	}
	for _, unauthorized := range []string{"", "secret-consumer"} {
		if got := f.must("GET", workspaceCatalogPath, unauthorized, nil, 200); got.data["workspace_pairing"] != true || strings.Contains(got.raw, service) || strings.Contains(got.raw, "workspace_issues") {
			t.Fatal(got.raw)
		}
	}
	a = managedApps("one", "root-A", true)
	a[2].Actions[0].Ready = false
	updateApps(t, ch, a)
	if got := managedProfiles(t, f, token); len(got) != 1 || got[0].Revision != old.Revision {
		t.Fatal(got)
	}
	a[2].Actions[0].Ready = true
	updateApps(t, ch, a)
	complete := managedProfiles(t, f, token)[0]
	if complete.Revision == old.Revision || len(complete.Members) != 11 {
		t.Fatal(complete)
	}
	apps := append(a, managedApps("two", "root-B", true)...)
	updateApps(t, ch, apps)
	updateApps(t, ch, apps)
	both := managedProfiles(t, f, token)
	if len(both) != 2 {
		t.Fatal(both)
	}
	other := both[0]
	if other.Ref == complete.Ref {
		other = both[1]
	}
	if other.Ref != "linux-151.two" || other.Members["read_file"] == complete.Members["read_file"] {
		t.Fatal(both)
	}
	if got := f.must("GET", "/api/v1/services/"+service, "secret-admin", nil, 200); got.data["workspace_host"] != "linux-151" || got.data["publish"].(map[string]any)["mcp"] != false {
		t.Fatal(got.raw)
	}
	f.must("DELETE", "/api/v1/services/"+service, "secret-admin", nil, 409)
	f.must("PUT", "/api/v1/services/"+service, "secret-admin", Service{Actions: []ServiceAction{}}, 409)
	f.must("PUT", "/api/v1/vmcps/"+service, "secret-admin", VMCP{}, 409)
	source := Source{Channel: "linux-151", App: "files-one", Action: "read_file"}
	request := map[string]any{"service": service, "action": complete.Members["read_file"], "arguments": map[string]any{}, "expected_source": source}
	const exec = "/api/v1/exec"
	f.must("POST", exec, "", request, 401)
	f.must("POST", exec, token, request, 400)
	request["workspace"] = old.workspaceSelection
	f.must("POST", exec, token, request, 409)
	request["workspace"] = other.workspaceSelection
	f.must("POST", exec, token, request, 409)
	request["workspace"] = complete.workspaceSelection
	request["expected_source"] = Source{Channel: "linux-151", App: "files-two", Action: "read_file"}
	f.must("POST", exec, token, request, 409)
	request["expected_source"] = source
	result := make(chan reply, 1)
	go func() { result <- f.request("POST", exec, token, request, nil) }()
	frame := readTestFrame(t, ch)
	if frame.App != "files-one" || frame.Context.AccessIdentity != "workspace:"+secretDigest("root-A")+":consumer:"+service+":OIS_TEST_WORKSPACES" {
		t.Fatal(frame)
	}
	if err := ch.WriteJSON(protocol.ResultFrame(frame.CallID, map[string]bool{"ok": true})); err != nil {
		t.Fatal(err)
	}
	if r := awaitReply(t, result); r.status != 200 || r.data["call_id"] != frame.CallID {
		t.Fatal(r.raw)
	}
	saved, err := os.ReadFile(f.s.cfg.Server.DataFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(saved), token) || strings.Contains(string(saved), "root-A") {
		t.Fatal("workspace secret or local root written to state")
	}
	ch.Close()
	awaitCondition(t, func() bool { return len(managedProfiles(t, f, token)) == 0 })
	f.must("POST", exec, token, request, 409)
	restart, err := New(f.config)
	if err != nil {
		t.Fatal(err)
	}
	defer restart.Close()
	if restart.state.WorkspaceHosts[service] != "linux-151" || len(restart.state.WorkspaceHosts) != 1 {
		t.Fatal(restart.state.WorkspaceHosts)
	}
	resumed := &fixture{t: t, s: restart, http: httptest.NewServer(restart.Handler()), config: f.config}
	defer resumed.http.Close()
	if len(managedProfiles(t, resumed, token)) != 0 {
		t.Fatal("restored offline workspace offered")
	}
	resumed.connectWithApps("linux-151", a)
	got := managedProfiles(t, resumed, token)
	if len(got) != 1 || got[0].Revision != complete.Revision {
		t.Fatal(got)
	}
}

func TestWorkspaceGrantIncludesFutureHostsAndRevokes(t *testing.T) {
	f := testFixture(t, nil)
	if got := f.must("GET", workspaceCatalogPath, "", nil, 200); got.data["workspace_pairing"] != nil {
		t.Fatal(got.raw)
	}
	f.connectWithApps("linux-151", managedApps("one", "root-A", true))
	if got := f.must("GET", workspaceCatalogPath, "", nil, 200); got.data["workspace_pairing"] != true {
		t.Fatal(got.raw)
	}
	pair := f.must("POST", "/api/v1/consumer/pairings", "", map[string]any{}, 201).data
	grant := f.must("POST", pair["verification_path"].(string)+"/approve", "secret-admin", map[string]any{"user_code": pair["user_code"], "workspaces": true}, 200).data
	bearer := f.must("POST", "/api/v1/consumer/pairings/"+pair["id"].(string)+"/token", "", map[string]any{"device_code": pair["device_code"]}, 200).data["access_token"].(string)
	if got := managedProfiles(t, f, bearer); len(got) != 1 {
		t.Fatal(got)
	}
	if got := f.must("GET", workspaceCatalogPath, bearer, nil, 200); got.data["workspace_pairing"] != nil {
		t.Fatal(got.raw)
	}
	f.connectWithApps("windows-local", managedApps("two", "root-B", true))
	if got := managedProfiles(t, f, bearer); len(got) != 2 {
		t.Fatal(got)
	}
	f.must("DELETE", "/api/v1/services/workbench", "secret-admin", nil, 204)
	if got := managedProfiles(t, f, bearer); len(got) != 2 {
		t.Fatal(got)
	}
	f.must("DELETE", "/api/v1/consumer/grants/"+grant["grant_id"].(string), "secret-admin", nil, 204)
	f.must("GET", workspaceCatalogPath, bearer, nil, 401)
}

func TestWorkspaceDoesNotGuessOrOverwrite(t *testing.T) {
	f := managedFixture(t)
	apps := managedApps("one", "A", false)
	apps[1].Workspace.RootID = secretDigest("B")
	c := f.connectWithApps("linux-151", apps)
	if got := managedProfiles(t, f, "workspace-secret"); len(got) != 0 {
		t.Fatal(got)
	}
	apps[1].Workspace.RootID = secretDigest("A")
	other := apps[1]
	other.App = "other-shell"
	updateApps(t, c, append(apps, other))
	if got := managedProfiles(t, f, "workspace-secret"); len(got) != 0 {
		t.Fatal(got)
	}
	const path = "/api/v1/services/ra-workspace-linux-151"
	f.must("PUT", path, "secret-admin", Service{Actions: []ServiceAction{}}, 201)
	updateApps(t, c, apps)
	if r := f.must("GET", workspaceCatalogPath, "workspace-secret", nil, 200); !strings.Contains(r.raw, "SERVICE_ID_CONFLICT") || strings.Contains(r.raw, "workspace_ref") {
		t.Fatal(r.raw)
	}
	if got := f.must("GET", path, "secret-admin", nil, 200); got.data["workspace_host"] != nil {
		t.Fatal(got.raw)
	}
	f.must("DELETE", path, "secret-admin", nil, 204)
	if got := managedProfiles(t, f, "workspace-secret"); len(got) != 1 {
		t.Fatal(got)
	}
	r := httptest.NewRequest("GET", "http://ois.example"+workspaceCatalogPath, nil)
	r.Header.Set("Authorization", "Bearer workspace-secret")
	wr := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(wr, r)
	if wr.Code != 403 {
		t.Fatalf("remote HTTP served workspace token: %d", wr.Code)
	}
}

func TestManagedWorkspaceLateRegistrationAndChannelRemoval(t *testing.T) {
	f := managedFixture(t)
	f.must("PUT", "/api/v1/channels/new-host", "secret-admin", Channel{ExpectedHostID: "new-host", CredentialEnv: "OIS_TEST_LINUX"}, 201)
	apps := managedApps("docs", "new-project", true)
	ch := f.connectWithApps("new-host", nil)
	if got := managedProfiles(t, f, "workspace-secret"); len(got) != 0 {
		t.Fatal(got)
	}
	updateApps(t, ch, apps[:1])
	if got := managedProfiles(t, f, "workspace-secret"); len(got) != 0 {
		t.Fatal(got)
	}
	updateApps(t, ch, apps[:2])
	first := managedProfiles(t, f, "workspace-secret")
	if len(first) != 1 || first[0].Ref != "new-host.docs" {
		t.Fatal(first)
	}
	apps[2].Workspace.Project = ""
	updateApps(t, ch, apps)
	if got := managedProfiles(t, f, "workspace-secret"); len(got) != 1 || len(got[0].Members) != 11 || got[0].Ref != first[0].Ref {
		t.Fatal(got)
	}
	updateApps(t, ch, apps[:1])
	if got := managedProfiles(t, f, "workspace-secret"); len(got) != 0 {
		t.Fatal(got)
	}
	updateApps(t, ch, apps)
	ch.Close()
	awaitCondition(t, func() bool { return len(managedProfiles(t, f, "workspace-secret")) == 0 })
	f.must("DELETE", "/api/v1/channels/new-host", "secret-admin", nil, 204)
	f.must("PUT", "/api/v1/channels/new-host", "secret-admin", Channel{ExpectedHostID: "new-host", CredentialEnv: "OIS_TEST_LINUX"}, 201)
	f.connectWithApps("new-host", apps)
	if got := managedProfiles(t, f, "workspace-secret"); len(got) != 1 || got[0].Ref != first[0].Ref {
		t.Fatal(got)
	}
}
