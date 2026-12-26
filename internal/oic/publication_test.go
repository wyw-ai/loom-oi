package oic

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestPublicationPreflightIsLocalAndConnectionScoped(t *testing.T) {
	cfg := Config{Connections: map[string]ConnectionConfig{"extra": {Name: "extra", ChannelID: "alt", InstanceID: "another", CredentialFile: "private-path"}}}
	cfg.Host.ID = "desk"
	cfg.Channel.ID = "primary"
	cfg.OIS.InstanceID = "main"
	h := &Host{config: cfg, device: newDeviceState(), peers: map[string]*connection{"default": {}, "extra": {}}}
	if _, ok := managementActions()["publication"]; ok {
		t.Fatal("local inspection was exposed to a remote caller")
	}
	in := map[string]any{"instance_id": "notes", "package": "notes-app", "grant_id": protocol.ID("grant_")}
	if _, err := h.publication(in); err == nil {
		t.Fatal("ambiguous connection")
	}
	probe := func() map[string]any {
		t.Helper()
		result, err := h.publication(in)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(result)
		if strings.Contains(string(raw), "private-path") {
			t.Fatal("exposed credential path")
		}
		return result.(map[string]any)
	}
	in["connection"] = "default"
	base := probe()
	in["connection"] = "extra"
	alt := probe()
	if base["instance_ref"] == alt["instance_ref"] || !strings.HasPrefix(alt["expected_identity"].(string), "connection:") || alt["next"] != "review_install_plan" {
		t.Fatal(alt)
	}
	e := cfg.Connections["extra"]
	e.Apps = []string{"allowed"}
	cfg.Connections["extra"] = e
	if v := probe(); v["next"] != "ask_host_owner_to_review_app_scope" || v["instance_ref"] != nil || v["expected_identity"] != nil {
		t.Fatal(v)
	}
	e.Apps = nil
	e.AppManagement = &AppManagementGrant{Publisher: "local"}
	cfg.Connections["extra"] = e
	if v := probe(); v["next"] != "use_existing_delegated_publication_policy" || v["instance_ref"] != nil {
		t.Fatal(v)
	}
	in["grant_id"] = "bad"
	if _, err := h.publication(in); err == nil {
		t.Fatal("malformed grant ID")
	}
	if len(h.device.Packages)+len(h.device.Instances)+len(h.device.Plans) != 0 {
		t.Fatal("diagnostic created state")
	}
}
