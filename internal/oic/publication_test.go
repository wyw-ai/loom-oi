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
	const alias = "OI_TEST_READER"
	t.Setenv(alias, "must-not-be-read")
	in["consumer_env"] = alias
	if _, err := h.publication(in); err == nil {
		t.Fatal("accepted both a grant ID and static consumer alias")
	}
	delete(in, "grant_id")
	for _, p := range cfg.profiles() {
		in["connection"] = p.Name
		ref := protocol.AutomaticInstanceRef(p.ChannelID, cfg.Host.ID, "notes", "notes-app")
		id := "consumer:" + ref + ":" + alias
		if p.Name == "extra" {
			id = p.scopedIdentity(id)
		}
		result := probe()
		if result["expected_identity"] != id || result["instance_id"] != p.InstanceID || result["instance_ref"] != ref || result["authorization"] != "unknown" || result["scope"] != nil {
			t.Fatal(result)
		}
	}
	in["connection"] = "extra"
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
	delete(in, "consumer_env")
	in["grant_id"] = "bad"
	if _, err := h.publication(in); err == nil {
		t.Fatal("malformed grant ID")
	}
	if len(h.device.Packages)+len(h.device.Instances)+len(h.device.Plans) != 0 {
		t.Fatal("diagnostic created state")
	}
}

func TestPublicationCredentialAliasSyntax(t *testing.T) {
	for _, env := range []string{"9.alias-name_1", strings.Repeat("X", 128)} {
		if err := ValidatePublicationIdentity("", env); err != nil {
			t.Fatal(err)
		}
	}
	for _, env := range []string{"Bearer secret", "VAR=value", "$VAR", "a:b", "path/name", strings.Repeat("X", 129)} {
		if err := ValidatePublicationIdentity("", env); err == nil || strings.Contains(err.Error(), env) {
			t.Fatal("invalid alias accepted or echoed")
		}
	}
}
