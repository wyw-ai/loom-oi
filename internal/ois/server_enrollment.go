package ois

import (
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

const (
	serverHostsRoute  = "GET /api/v1/host/enrollments"
	serverInviteRoute = "POST /api/v1/host/enrollments"
)

// A provisioning service may read channel identities and enroll a fresh OIC.
// This does not delegate OIS administration, OIC management or any workspace.
type ServerEnrollmentConfig struct {
	IssuerEnv string `yaml:"issuer_env" json:"issuer_env"`
}

func (c ServerEnrollmentConfig) validate(cfg Config) error {
	value := os.Getenv(c.IssuerEnv)
	if !validID(c.IssuerEnv) || len(strings.Fields(value)) != 1 || strings.TrimSpace(value) != value ||
		strings.HasPrefix(value, pairedPrefix) {
		return fmt.Errorf("server_enrollment.issuer_env must name a nonempty bearer credential")
	}
	d := cfg.DeviceInvites
	if value == cfg.Admin.token() || d != nil && (value == os.Getenv(d.IssuerEnv) || value == os.Getenv(d.ConsumerEnv)) {
		return fmt.Errorf("server_enrollment requires a dedicated credential")
	}
	return nil
}

func (c *ServerEnrollmentConfig) matches(value string) bool {
	return c != nil && c.IssuerEnv != "" && matchesEnv(value, c.IssuerEnv)
}

// Revoking the issuer also revokes its outstanding invitations. No long-lived
// bearer credential is stored in a pairing record or sent to the equipment.
func (s *Server) serverIssuerActive(digest string) bool {
	if c := s.cfg.ServerEnrollment; c != nil {
		if value := os.Getenv(c.IssuerEnv); value != "" && secretDigest(value) == digest {
			return true
		}
	}
	value := s.cfg.Admin.token()
	return value != "" && secretDigest(value) == digest
}

func (s *Server) hostBoundLocked(host string) bool {
	for id, ch := range s.state.Channels {
		if id == host || ch.ExpectedHostID == host {
			return true
		}
	}
	return false
}

type enrolledServer struct {
	HostID    string `json:"host_id"`
	ChannelID string `json:"channel_id"`
	Name      string `json:"name"`
	Online    bool   `json:"online"`
}

func (s *Server) enrolledServersLocked() []enrolledServer {
	hosts := make([]enrolledServer, 0, len(s.state.Channels))
	for _, id := range keys(s.state.Channels) {
		if s.sdkPeerLocked(id) != "" {
			continue
		}
		ch := s.state.Channels[id]
		name := ch.Description
		if name == "" {
			name = s.snapshots[id].Host.Name
		}
		if name == "" {
			name = ch.ExpectedHostID
		}
		c := s.registeredLocked(id)
		hosts = append(hosts, enrolledServer{
			HostID: ch.ExpectedHostID, ChannelID: id, Name: name,
			Online: c != nil && c.registered && c.hostID == ch.ExpectedHostID,
		})
	}
	return hosts
}

func (s *Server) enrollmentAuthorized(w http.ResponseWriter, r *http.Request) bool {
	if !s.pairingTransport(w, r) {
		return false
	}
	issuer := token(r)
	if !s.cfg.ServerEnrollment.matches(issuer) && !(s.cfg.Admin.configured() && s.adminAuthorized(issuer)) {
		writeError(w, 401, "", protocol.Err("UNAUTHENTICATED", "server enrollment credential required"))
		return false
	}
	return true
}

func (s *Server) serverEnrollments(w http.ResponseWriter, r *http.Request) {
	if !s.enrollmentAuthorized(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		s.mu.RLock()
		id, hosts := s.state.InstanceID, s.enrolledServersLocked()
		s.mu.RUnlock()
		writeJSON(w, 200, map[string]any{"instance_id": id, "hosts": hosts})
		return
	}
	var req struct {
		HostID string `json:"host_id"`
		Name   string `json:"name"`
	}
	if readJSON(w, r, &req) != nil || len(req.HostID) > 64 || (req.HostID != "" && !validID(req.HostID)) || len(req.Name) > 256 {
		writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "invalid Host identity"))
		return
	}
	if req.HostID == "" {
		req.HostID = protocol.ID("host-")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hostBoundLocked(req.HostID) {
		writeError(w, 409, "", protocol.Err("HOST_BOUND", "Host already has a channel, verify the existing connection"))
		return
	}
	p := &hostPairing{HostID: req.HostID, Name: strings.TrimSpace(req.Name), Approved: true, ServerIssuer: secretDigest(token(r))}
	id, poll := s.reserveHostLocked(w, p)
	if id == "" {
		return
	}
	writeJSON(w, 201, map[string]any{
		"instance_id": s.state.InstanceID, "host_id": p.HostID, "channel_id": p.HostID,
		"pairing_id": id, "poll_token": poll, "expires_at": p.Expires,
	})
}
