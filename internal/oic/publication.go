package oic

import (
	"errors"
	"regexp"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

var pairingGrantID = regexp.MustCompile(`^grant_[0-9a-f]{32}$`)

// ValidatePublicationIdentity accepts only a grant ID or an OIS credential
// alias. The CLI also checks these before sending anything to the local Host.
func ValidatePublicationIdentity(grant, env string) error {
	if grant != "" && env != "" {
		return errors.New("choose --grant-id or --consumer-env")
	}
	if grant != "" && !pairingGrantID.MatchString(grant) {
		return errors.New("--grant-id requires a pairing grant ID")
	}
	if env != "" && !protocol.ValidIdentifier(env) {
		return errors.New("--consumer-env requires the OIS credential_env name")
	}
	return nil
}

// Local-only planning for an ordinary instance. No changes to connection
// policy, no requests to OIS, and no claims about consumer authorization.
func (h *Host) publication(in map[string]any) (any, error) {
	name, pkg := str(in, "instance_id"), str(in, "package")
	grant, env := str(in, "grant_id"), str(in, "consumer_env")
	if err := ValidatePublicationIdentity(grant, env); err != nil {
		return nil, err
	}
	if !validInstanceName(name) || reservedApp(name) {
		return nil, errors.New("expected an ordinary instance name")
	}
	h.lifecycle.Lock()
	defer h.lifecycle.Unlock()
	h.mu.RLock()
	defer h.mu.RUnlock()
	cfg := h.linkConfigLocked()
	p, err := cfg.profile(str(in, "connection"))
	if err != nil {
		return nil, err
	}
	a := h.apps[name]
	i, exists := h.device.Instances[name]
	if pkg == "" {
		pkg = i.Package
	}
	if !projectID.MatchString(pkg) || exists && i.Package != pkg || a != nil && (a.instanceID != name || a.spec.definition.App.Code != pkg) {
		return nil, errors.New("specify --package for a new instance or check the installed package and instance name")
	}
	peer := h.peers[p.Name]
	result := map[string]any{
		"host": cfg.Host.ID, "app": name, "package": pkg, "connection": p.Name, "channel": p.ChannelID, "instance_id": p.InstanceID,
		"connected": peer != nil, "installed": h.device.Packages[pkg].Name != "", "created": exists, "registered": false, "published": false,
		"ready":         a != nil && statusOf(a).Ready,
		"authorization": "unknown",
	}
	switch {
	case !p.allows(name, ""):
		result["next"] = "ask_host_owner_to_review_app_scope"
	case p.AppManagement != nil || i.DevicePublisher != "" || a != nil && (a.delegatedBy != "" || a.workspace != nil || a.management || a.manager != nil):
		result["next"] = "use_existing_delegated_publication_policy"
	default:
		ref := protocol.AutomaticInstanceRef(p.ChannelID, cfg.Host.ID, name, pkg)
		result["instance_ref"] = ref
		var id string
		if grant != "" {
			id = protocol.PairingIdentity(grant, ref)
		} else if env != "" {
			id = protocol.ConsumerIdentity(env, ref)
		}
		if id != "" {
			if _, secondary := cfg.Connections[p.Name]; secondary {
				id = p.scopedIdentity(id)
			}
			result["expected_identity"] = id
		}
		if peer != nil && a != nil {
			snap := peer.confirmed[name]
			registered := snap.app == a && snap.ack == a.publication
			result["registered"] = registered
			result["published"] = registered && peer.published[ref] == name
		}
		switch {
		case p.Paused || peer == nil:
			result["next"] = "check_host_connection"
		case !exists && result["installed"] == false:
			result["next"] = "review_install_plan"
		case !exists:
			result["next"] = "create_instance"
		case a == nil:
			result["next"] = "start_instance"
		case result["ready"] == false:
			result["next"] = "check_instance_health"
		case result["registered"] == false:
			result["next"] = "wait_for_registration"
		case result["published"] == false:
			result["next"] = "ask_ois_admin_to_check_publication_policy"
		default:
			result["next"] = "verify_consumer_catalog_or_request_admin_approval"
			result["scope"] = map[string]string{"instance_ref": ref, "host": cfg.Host.ID, "app": name}
		}
	}
	return result, nil
}
