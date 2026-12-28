package ois

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"regexp"
	"time"

	"github.com/wyw-ai/loom-core/storage"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

const verifyHostRoute = "POST /api/v1/host/enrollments/verify"

var enrollmentChallenge = regexp.MustCompile(`^[A-Za-z0-9_-]{32,128}$`)

// A proof belongs to one registered connection, not just a reusable device
// name. Its map key binds host, channel and challenge without storing the nonce.
type hostProof struct {
	Session string    `json:"session"`
	Expires time.Time `json:"expires"`
	Used    bool      `json:"used,omitempty"`
}

func (c *connection) proofIdentity() string {
	if c.ownership.Generation != 0 {
		// Also available to a replica that did not accept the WebSocket.
		return fmt.Sprintf("%s:%d", c.ownership.Instance, c.ownership.Generation)
	}
	return c.proofSession
}

// Commit proof acceptance/consumption with the same fencing as live
// registrations. Consumed records are retained until expiry to reject replay.
func (s *Server) saveHostProofLocked(c *connection, key string, p hostProof) error {
	next := s.state
	next.HostProofs = make(map[string]hostProof)
	now := time.Now()
	for k, v := range s.state.HostProofs {
		if now.Before(v.Expires) {
			next.HostProofs[k] = v
		}
	}
	next.HostProofs[key] = p
	if len(next.HostProofs) > 1024 {
		return fmt.Errorf("too many pending host proofs")
	}
	err := s.saveCatalogLocked(next, func(ctx context.Context, tx *sql.Tx) error {
		return s.native.store.CheckOwner(ctx, tx, c.ownership)
	})
	if err == nil {
		s.state = next
	}
	return err
}

func (c *connection) proveHost(f protocol.Frame) outcome {
	if c.proofSession == "" || f.App != "oic" || f.Type != "request" || f.Action != "prove" || f.ParentCallID != "" || f.WorkerID != "" || f.OperationID != "" {
		return outcome{err: protocol.Err("FORBIDDEN", "authenticated local OIC required")}
	}
	challenge, _ := f.Input["challenge"].(string)
	if len(f.Input) != 2 || !enrollmentChallenge.MatchString(challenge) {
		return outcome{err: protocol.Err("INVALID_REQUEST", "invalid host challenge")}
	}
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.live[c.channel] != c || !c.registered || s.state.InstanceID != f.Input["instance_id"] {
		return outcome{err: protocol.Err("INSTANCE_CHANGED", "OIS or channel changed")}
	}
	key := storage.Digest(c.hostID, c.channel, challenge)
	proof := s.state.HostProofs[key]
	now := time.Now().UTC()
	if now.Before(proof.Expires) {
		if proof.Used || proof.Session != c.proofIdentity() {
			return outcome{err: protocol.Err("PROOF_EXPIRED", "request a fresh host challenge")}
		}
	} else {
		proof = hostProof{Session: c.proofIdentity(), Expires: now.Add(2 * time.Minute)}
		if err := s.saveHostProofLocked(c, key, proof); err != nil {
			return outcome{err: protocol.Err("UNAVAILABLE", "cannot persist host proof")}
		}
	}
	return appReply(map[string]any{"instance_id": s.state.InstanceID, "host_id": c.hostID, "channel_id": c.channel, "expires_at": proof.Expires})
}

func (s *Server) verifyHostProof(w http.ResponseWriter, r *http.Request) {
	if !s.enrollmentAuthorized(w, r) {
		return
	}
	var req struct {
		Host      string `json:"host_id"`
		Channel   string `json:"channel_id"`
		Challenge string `json:"challenge"`
	}
	if r.Header.Get("Loom-Expected-Instance") == "" || readJSON(w, r, &req) != nil ||
		!validID(req.Host) || !validID(req.Channel) || !enrollmentChallenge.MatchString(req.Challenge) {
		writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "expected instance, host, channel and challenge required"))
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := storage.Digest(req.Host, req.Channel, req.Challenge)
	p := s.state.HostProofs[key]
	c := s.registeredLocked(req.Channel)
	if p.Used || !time.Now().Before(p.Expires) || c == nil || !c.registered || c.hostID != req.Host || p.Session != c.proofIdentity() {
		writeError(w, 410, "", protocol.Err("PROOF_EXPIRED", "live proof required, request a fresh host challenge"))
		return
	}
	p.Used = true
	if err := s.saveHostProofLocked(c, key, p); err != nil {
		writeError(w, 503, "", protocol.Err("UNAVAILABLE", "cannot consume host proof"))
		return
	}
	writeJSON(w, 200, map[string]any{"instance_id": s.state.InstanceID, "host_id": req.Host, "channel_id": req.Channel, "verified": true})
}
