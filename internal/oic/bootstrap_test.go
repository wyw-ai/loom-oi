package oic

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/wyw-ai/loom-oi/internal/protocol"
	"gopkg.in/yaml.v3"
)

func TestBootstrapManifest(t *testing.T) {
	r := BootstrapRelease{Kind: "app", Name: "demo", Version: "1.0.0", Platform: "linux", Arch: "amd64", URL: "https://dist.example/demo.zip", SHA256: strings.Repeat("a", 64), Size: 100}
	data, _ := json.Marshal(map[string]any{"version": 1, "publisher": "approved", "packages": []BootstrapRelease{r}})
	path := filepath.Join(t.TempDir(), "manifest.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	pin, _ := fileDigest(path)
	if _, err := ReadBootstrapManifest(path, pin, "approved"); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBootstrapManifest(path, pin, "other"); err == nil {
		t.Fatal("publisher mismatch")
	}
	if _, err := ReadBootstrapManifest(path, "", "approved"); err == nil {
		t.Fatal("missing pin")
	}
	if err := validateBootstrap([]BootstrapRelease{r, r}); err == nil {
		t.Fatal("ambiguous release")
	}
	for _, u := range []string{"../x.zip", "//other-host/share/app.zip", "http://test/a.zip", "https://user@host/release.zip", "https://host/item.zip?secret=x"} {
		r.URL = u
		if err := validateBootstrap([]BootstrapRelease{r}); err == nil {
			t.Fatal("accepted untrusted source")
		}
	}
}

func TestBootstrapSourceIsolation(t *testing.T) {
	home, other := deviceRegistryPeer("home"), deviceRegistryPeer("other")
	home.profile.AppManagement = &AppManagementGrant{Publisher: "lab", Bootstrap: []BootstrapRelease{{Kind: "app", Name: "agent", Version: "1.0.0", Size: 64, URL: "https://dist.example/agent.zip", SHA256: strings.Repeat("c", 64), Platform: runtime.GOOS, Arch: runtime.GOARCH}}}
	h := &Host{device: newDeviceState(), peers: map[string]*connection{"home": home, "other": other}}
	origin := context.WithValue(t.Context(), originKey{}, home)
	if s, err := h.operatorSource(origin); err != nil || s.name != "home" || s.isBootstrap() {
		t.Fatal("live Registry must take precedence")
	}
	home.registry = nil
	s, err := h.operatorSource(origin)
	if err != nil || !s.isBootstrap() {
		t.Fatal("approved bootstrap missing", err)
	}
	if otherSource := h.selectRegistry(context.WithValue(t.Context(), originKey{}, other), s.name); otherSource.name != "" {
		t.Fatal("exposed source to other peer")
	}
	r := &RegistryOrigin{Name: s.name, Binding: hashValue(s.binding), InstanceRef: s.binding.InstanceRef, Instance: s.instance, Endpoint: s.endpoint, Kind: "app", Package: "agent", Publisher: "lab", Version: "1.0.0", Size: 64}
	pin := home.profile.AppManagement.Bootstrap[0]
	if !h.operatorArtifact(origin, r, pin.URL, pin.SHA256) || h.operatorArtifact(origin, r, "https://other.example/agent.zip", pin.SHA256) {
		t.Fatal("incorrect source authorization")
	}
	home.profile.AppManagement.Bootstrap = nil
	if h.operatorArtifact(origin, r, pin.URL, pin.SHA256) {
		t.Fatal("approval remained active after withdrawal")
	}
}

func TestBootstrapUpgradeRestriction(t *testing.T) {
	approved := deviceInstance{Name: "editor", Package: "editor", Bundle: "suite", DevicePublisher: "official", Exports: &protocol.AppExports{Actions: []string{"open"}}}
	source := RegistryOrigin{Kind: "bundle", Package: "suite", EntryApp: "editor", Publisher: "official"}
	next := devicePackage{Name: "editor", Registry: &source, Actions: []string{"open", "write"}}
	if err := approved.checkDeviceUpgrade(next); err != nil {
		t.Fatal(err)
	}
	if len(approved.Exports.Actions) != 1 {
		t.Fatal("granted an unapproved action")
	}
	for _, field := range []*string{&source.Package, &source.Kind, &source.Publisher, &source.EntryApp} {
		before := *field
		*field = "other"
		if approved.checkDeviceUpgrade(next) == nil {
			t.Fatalf("source changed: %s", before)
		}
		*field = before
	}
	next.Actions = []string{"write"}
	if approved.checkDeviceUpgrade(next) == nil {
		t.Fatal("accepted a withdrawn action")
	}
}

// A real OIC connects over TLS, is not offered a Registry and still plans,
// installs, publishes, invokes and upgrades a locally pinned single-entry Bundle.
func TestBootstrapWithoutRegistry(t *testing.T) {
	type obj = map[string]any
	dir := t.TempDir()
	const descriptor = `version: 1
bundle: {code: demo-base, version: "VERSION"}
packages: [{path: entry/app.yaml}]
instances: [{id: fixture, package: fixture, autostart: true, config: {}}]
`
	grant := &AppManagementGrant{Publisher: "approved"}
	for _, version := range []string{"1.0.0", "1.1.0"} {
		def := fixtureDefinition(t)
		def.App.Version = version
		raw, err := yaml.Marshal(def)
		if err != nil {
			t.Fatal(err)
		}
		archive, digest := packageZip(t, map[string][]byte{"entry/app.yaml": raw, "bundle.yaml": []byte(strings.ReplaceAll(descriptor, "VERSION", version))})
		path := filepath.Join(dir, version+".zip")
		if err := os.WriteFile(path, archive, 0600); err != nil {
			t.Fatal(err)
		}
		grant.Bootstrap = append(grant.Bootstrap, BootstrapRelease{
			Kind: "bundle", Name: "demo-base", EntryApp: "fixture", Version: version,
			Capabilities: []string{"deployment", "部署"}, Platform: runtime.GOOS, Arch: runtime.GOARCH,
			URL: path, SHA256: digest, Size: int64(len(archive))})
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/loom-oi" {
			json.NewEncoder(w).Encode(obj{"instance_id": "lab", "product": "loom-oi"})
			return
		}
		if r.Header.Get("Authorization") != "Bearer test-device" {
			http.Error(w, "no", 401)
			return
		}
		up := websocket.Upgrader{}
		ws, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer ws.Close()
		for {
			var f, reply protocol.Frame
			if ws.ReadJSON(&f) != nil {
				return
			}
			switch f.Type {
			case "bind":
				reply.Type = "bound"
			case "ping":
				reply.Type = "pong"
			case "register":
				reply.Type = "registered"
				for _, app := range f.Apps {
					if app.App == "fixture" {
						if app.DevicePublisher != "approved" || app.Exports == nil || app.Exports.Name != protocol.DeviceInstanceRef("device", "fixture") {
							t.Error("wrong publication")
							return
						}
						reply.PublishedApps = map[string]string{app.Exports.Name: app.App}
					}
				}
			default:
				t.Errorf("unexpected frame %s", f.Type)
				return
			}
			if ws.WriteJSON(reply) != nil {
				return
			}
		}
	}))
	defer server.Close()
	ca, key, cfg := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "test.key"), filepath.Join(dir, "oic.yaml")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte("test-device"), 0600); err != nil {
		t.Fatal(err)
	}
	var c Config
	c.Host.ID, c.Channel.ID, c.Version = "device", "device", 1
	c.OIS = ConnectionConfig{URL: server.URL, InstanceID: "lab", CAFile: ca, CredentialFile: key, AppManagement: grant}
	c.AppConfig = map[string]map[string]any{"fixture": {"port": 18855}}
	writeYAML(t, cfg, c)
	h, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	defer func() { cancel(); <-done }()
	var peer *connection
	eventually(t, func() bool { h.mu.RLock(); defer h.mu.RUnlock(); peer = h.peers["default"]; return peer != nil })
	request := func(action string, in obj) protocol.Frame {
		return h.receiveInvoke(ctx, peer, protocol.Frame{Type: "invoke", App: "oic", Action: action, Input: in, CallID: protocol.ID("call_"), Context: protocol.Context{InstanceRef: "oic-device", AccessIdentity: "oic-manager:device:device"}})
	}
	call := func(action string, in obj) obj {
		t.Helper()
		f := request(action, in)
		if f.Error != nil {
			t.Fatalf("%s: %v", action, f.Error)
		}
		if strings.Contains(string(f.Result), "18855") || strings.Contains(string(f.Result), ".zip") {
			t.Fatal("exposed local source or settings")
		}
		return resultMap(t, f)
	}
	search := call("search_packages", obj{"keyword": "部署 管理 machine", "limit": 1})
	if search["source"] != "bootstrap" || len(search["items"].([]any)) != 1 || search["next_cursor"] != "1" {
		t.Fatal(search)
	}
	first := search["items"].([]any)[0].(obj)
	if first["entry_app"] != "fixture" || first["publisher_allowed"] != true {
		t.Fatal(first)
	}
	preview := func(name string) obj {
		return obj{"source": "bundle/approved/demo-base", "version": "1.0.0", "sha256": first["sha256"], "instance": obj{"name": name}}
	}
	if request("plan_install", preview("other")).Error == nil {
		t.Fatal("accepted entry substitution")
	}
	custom := preview("fixture")
	custom["instance"] = obj{"name": "fixture", "config": obj{"port": 19000}}
	if request("plan_install", custom).Error == nil {
		t.Fatal("operator changed local settings")
	}
	wrong := preview("fixture")
	wrong["sha256"] = strings.Repeat("b", 64)
	if request("plan_install", wrong).Error == nil {
		t.Fatal("accepted digest substitution")
	}
	p := call("plan_install", preview("fixture"))
	if p["bundle"] != "demo-base" || p["instances"].([]any)[0].(obj)["instance_id"] != "fixture" {
		t.Fatal(p)
	}
	if request("plan_install", obj{"source": "bundle/approved/demo-base", "version": "1.0.0", "instance": obj{"name": "fixture"}, "inputs": obj{"port": 1}}).Error == nil {
		t.Fatal("accepted undeclared inputs")
	}
	installed := call("install_app", obj{"plan_id": p["plan_id"]})
	if installed["instances"].([]any)[0].(obj)["published"] != true {
		t.Fatal(installed)
	}
	retry := call("install_app", obj{"plan_id": p["plan_id"]})
	if retry["installed"] != true {
		t.Fatal("same-plan retry failed")
	}
	invoke := func() {
		t.Helper()
		h.mu.RLock()
		revision := h.apps["fixture"].deviceBinding
		h.mu.RUnlock()
		out := h.receiveInvoke(ctx, peer, protocol.Frame{Type: "invoke", App: "fixture", Action: "echo", Input: obj{}, CallID: protocol.ID("call_"), Context: protocol.Context{InstanceRef: protocol.DeviceInstanceRef("device", "fixture"), AccessIdentity: "operator", BindingRevision: revision}})
		if out.Error != nil {
			t.Fatal(out.Error)
		}
	}
	invoke()
	update := call("upgrade_app", obj{"name": "bundle:demo-base", "version": "latest", "dry_run": true})
	if update["version"] != "1.1.0" {
		t.Fatal(update)
	}
	call("upgrade_app", obj{"name": "bundle:demo-base", "version": "1.1.0", "sha256": update["sha256"], "restart": true})
	invoke()
}
