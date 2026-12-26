package ois

import (
	"encoding/json"
	"net/http"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// Extend one existing consumer pairing with one ordinary, currently published
// instance. A grant ID locates the pairing. It is never an authenticator.
func (s *Server) extendGrant(w http.ResponseWriter, r *http.Request) {
	if !s.approvalAuth(w, r) {
		return
	}
	var req struct {
		InstanceRef string `json:"instance_ref"`
		Host        string `json:"host"`
		App         string `json:"app"`
		DryRun      bool   `json:"dry_run"`
		Revision    string `json:"revision"`
	}
	if readJSON(w, r, &req) != nil || !validID(req.InstanceRef) || !validID(req.Host) || !validID(req.App) || req.DryRun == (req.Revision != "") {
		writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "provide one instance_ref, host and app and either dry_run=true or the reviewed revision"))
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var digest string
	var grant consumerGrant
	for key, g := range s.state.ConsumerGrants {
		if g.ID == r.PathValue("grant") {
			digest, grant = key, g
			break
		}
	}
	if digest == "" {
		writeError(w, 404, "", protocol.Err("NOT_FOUND", "unknown or revoked grant; verify the pairing ID or approve a new pairing"))
		return
	}
	id := req.InstanceRef
	pub := s.state.Published[id]
	svc, ok := s.state.Bindings[id]
	if !ok || pub.Host != req.Host || pub.App != req.App {
		writeError(w, 409, "", protocol.Err("PUBLICATION_CHANGED", "verify the current host, app and instance_ref against the OIS publication"))
		return
	}
	// No crossing from a device, project, subject, management or credential
	// policy into an ordinary pairing. Those scopes have their own approval.
	if !pub.Automatic || pub.DeviceApp || pub.Management || pub.Aggregate || pub.EnrollmentSubject != "" ||
		s.state.WorkspaceHosts[id] != "" || svc.Access.CredentialEnv != pairedOnly ||
		protocol.AutomaticInstanceRef(pub.Channel, pub.Host, pub.App, pub.Package) != id {
		writeError(w, 403, "", protocol.Err("SCOPE_UNSUPPORTED", "use the original approval flow for this publication"))
		return
	}
	live := s.registeredLocked(pub.Channel)
	if s.sdkPeerLocked(pub.Channel) == "" && (live == nil || !live.registered) {
		writeError(w, 409, "", protocol.Err("HOST_OFFLINE", "wait for the host to register before approving the publication"))
		return
	}
	actions, events := []string{}, []string{}
	contracts := []protocol.ActionInfo{}
	for _, member := range svc.Actions {
		a, ready := s.catalogActionLocked(member.Source)
		if !ready {
			writeError(w, 409, "", protocol.Err("PUBLICATION_CHANGED", "wait for the instance to be ready and preview again"))
			return
		}
		contracts = append(contracts, a)
		actions = append(actions, member.Name)
	}
	for _, member := range svc.Events {
		events = append(events, member.Name)
	}
	previous, exists := grant.Instances[id]
	if exists && previous != svc.Access {
		writeError(w, 409, "", protocol.Err("SCOPE_CHANGED", "review the existing pairing before changing its access"))
		return
	}
	// Bind the decision to this exact server, pairing, old scope, source and
	// exposed members. No authorization or approval tickets are created here.
	raw, err := json.Marshal([]any{s.state.InstanceID, grant, id, pub, svc, contracts})
	if err != nil {
		writeError(w, 500, "", protocol.Err("INTERNAL_ERROR", "unable to review the publication"))
		return
	}
	revision := secretDigest(string(raw))
	result := map[string]any{"instance_id": s.state.InstanceID, "grant_id": grant.ID, "instance_ref": id, "host": pub.Host,
		"channel": pub.Channel, "app": pub.App, "package": pub.Package, "actions": actions, "events": events,
		"dry_run": req.DryRun, "granted": exists, "changed": false, "revision": revision, "next": "refresh_consumer_catalog"}
	if req.DryRun && !exists {
		result["next"] = "review_instance_and_approve_revision"
	}
	if !req.DryRun && !exists {
		if req.Revision != revision {
			writeError(w, 409, "", protocol.Err("REVIEW_STALE", "the pairing or publication differs from the reviewed revision; preview again"))
			return
		}
		next := cloneState(s.state)
		g := next.ConsumerGrants[digest]
		if g.Instances == nil {
			g.Instances = map[string]Access{}
		}
		g.Instances[id] = svc.Access
		next.ConsumerGrants[digest] = g
		if err := s.saveLocked(next); err != nil {
			writeError(w, 503, "", protocol.Err("UNAVAILABLE", "could not confirm the change; check the grant before retrying"))
			return
		}
		s.state = next
		result["changed"], result["granted"] = true, true
	}
	writeJSON(w, 200, result)
}
