package ois

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/base32"
	"encoding/hex"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

const pairingLifetime = 10 * time.Minute
const pairedPrefix = "oi_consumer_"

//go:embed pairing.html
var pairingPage []byte

type consumerGrant struct {
	ID         string            `json:"id"`
	Services   map[string]Access `json:"services"`
	Workspaces bool              `json:"workspaces,omitempty"`
}

func (g consumerGrant) permits(id string, access Access) bool {
	old, ok := g.Services[id]
	return ok && old == access && (access.CredentialEnv == "" || os.Getenv(access.CredentialEnv) != "")
}

type consumerPairing struct {
	deviceHash string
	userCode   string
	expires    time.Time
	issued     string
}

func secretDigest(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

func (s *Server) registerConsumerRoutes() {
	s.pairings = make(map[string]*consumerPairing)
	s.mux.HandleFunc("GET /.well-known/loom-oi", func(w http.ResponseWriter, r *http.Request) {
		s.mu.RLock()
		id := s.state.InstanceID
		s.mu.RUnlock()
		writeJSON(w, 200, map[string]any{"product": "loom-oi", "protocol": "loom-oi-connect.v1", "instance_id": id})
	})
	s.mux.HandleFunc("GET /api/v1/consumer/services", s.consumerServices)
	s.mux.HandleFunc("POST /api/v1/consumer/pairings", s.startPairing)
	s.mux.HandleFunc("POST /api/v1/consumer/pairings/{id}/token", s.exchangePairing)
	s.mux.HandleFunc("GET /pair/{id}", s.pairingForm)
	s.mux.HandleFunc("GET /pair/{id}/services", s.pairingScopes)
	s.mux.HandleFunc("POST /pair/{id}/approve", s.approvePairing)
	s.mux.HandleFunc("GET /api/v1/consumer/grants", s.manageGrants)
	s.mux.HandleFunc("DELETE /api/v1/consumer/grants/{grant}", s.manageGrants)
}

func (s *Server) consumerServices(w http.ResponseWriter, r *http.Request) {
	bearer := token(r)
	s.mu.Lock()
	grant, paired := s.state.ConsumerGrants[secretDigest(bearer)]
	workspaceAccess := grant.Workspaces || s.workspaceCredential(bearer)
	if workspaceAccess && s.workspaceDirty {
		if err := s.reconcileWorkspacesLocked(); err != nil {
			s.mu.Unlock()
			writeError(w, 500, "", protocol.Err("INTERNAL_ERROR", "cannot persist managed workspace services"))
			return
		}
	}
	services := []map[string]any{}
	workspacePairing := !workspaceAccess && (s.cfg.Workspaces.CredentialEnv != "" || s.hasWorkspaceAppsLocked())
	requiresPairing := !paired && !workspaceAccess && (len(s.state.Services) == 0 || workspacePairing)
	acceptedBearer := paired || bearer == "" || workspaceAccess
	for _, id := range keys(s.state.Services) {
		svc, _, authErr := s.accessedServiceLocked(id, bearer, r.TLS != nil, false)
		if authErr != nil {
			if !paired && authErr.Code == "UNAUTHENTICATED" {
				requiresPairing = true
			}
			continue
		}
		if s.state.WorkspaceHosts[id] != "" && len(s.workspaces[id]) == 0 {
			continue
		}
		if svc.Access.CredentialEnv != "" {
			acceptedBearer = true
		}
		actions := make([]map[string]any, 0, len(svc.Actions))
		ready := true
		for _, member := range svc.Actions {
			m := s.resolveMemberLocked(member)
			schema := m.InputSchema
			if schema == nil {
				ready = false
				break
			}
			actions = append(actions, map[string]any{"name": m.Name, "description": m.Description, "inputSchema": schema, "source": m.Source})
		}
		row := map[string]any{"id": id, "actions": actions, "ready": ready}
		if profiles := s.workspaces[id]; len(profiles) != 0 {
			row["workspaces"] = profiles
		}
		if !ready {
			row["actions"] = []any{}
			row["error"] = "published Action schema is unavailable"
		}
		services = append(services, row)
	}
	id := s.state.InstanceID
	reply := map[string]any{"instance_id": id, "services": services, "requires_pairing": requiresPairing}
	if workspacePairing {
		reply["workspace_pairing"] = true
	}
	if workspaceAccess {
		reply["workspace_issues"] = s.workspaceIssues
	}
	s.mu.Unlock()
	if !acceptedBearer {
		writeError(w, 401, "", protocol.Err("UNAUTHENTICATED", "consumer credential is unknown"))
		return
	}
	if !writeBoundedJSON(w, 200, reply) {
		writeError(w, 422, "", protocol.Err("RESULT_TOO_LARGE", "consumer catalog exceeds the transport limit"))
	}
}

// Pairing credentials must not cross an unencrypted remote connection. Require both the
// local peer and a loopback Host for HTTP, never infer transport from forwarded headers.
func (s *Server) securePairing(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(peer)
	if err != nil || ip == nil || (!ip.IsLoopback() && ip.String() != s.cfg.Server.HostLoopbackPeer) {
		return false
	}
	host := (&url.URL{Host: r.Host}).Hostname()
	return strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()
}

func (s *Server) pairingTransport(w http.ResponseWriter, r *http.Request) bool {
	if s.securePairing(r) {
		return true
	}
	writeError(w, 403, "", protocol.Err("HTTPS_REQUIRED", "use the OIS HTTPS endpoint or loopback for pairing"))
	return false
}

// When the management API is intentionally anonymous, control of the OIS state
// directory authorizes the human approver. Merely arriving from a proxy is insufficient.
func (s *Server) localPairingKey() (string, error) {
	path := s.cfg.Server.DataFile + ".pairing-key"
	existing, err := os.ReadFile(path)
	if err == nil {
		return strings.TrimSpace(string(existing)), nil
	}
	if !os.IsNotExist(err) {
		return "", err
	}
	key := protocol.ID("oi_approve_")
	f, err := createPairingKeyFile(path)
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(key + "\n")
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		_ = os.Remove(path)
		if err != nil {
			return "", err
		}
		return "", closeErr
	}
	return key, nil
}

func (s *Server) approvalAuth(w http.ResponseWriter, r *http.Request) bool {
	if !s.pairingTransport(w, r) {
		return false
	}
	t := token(r)
	ok := false
	if s.cfg.Admin.TokenEnv != "" {
		ok = matchesEnv(t, s.cfg.Admin.TokenEnv)
	} else {
		s.mu.Lock()
		key, err := s.localPairingKey()
		s.mu.Unlock()
		ok = err == nil && key != "" && subtle.ConstantTimeCompare([]byte(key), []byte(t)) == 1
	}
	if !ok {
		writeError(w, 401, "", protocol.Err("UNAUTHENTICATED", "OIS administrator authorization is required"))
	}
	return ok
}

func (s *Server) startPairing(w http.ResponseWriter, r *http.Request) {
	if !s.pairingTransport(w, r) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for id, p := range s.pairings {
		if !now.Before(p.expires) {
			delete(s.pairings, id)
		}
	}
	if len(s.pairings) >= 128 {
		writeError(w, 429, "", protocol.Err("CAPACITY_EXCEEDED", "too many pending pairings"))
		return
	}
	if s.cfg.Admin.TokenEnv == "" {
		if _, err := s.localPairingKey(); err != nil {
			writeError(w, 500, "", protocol.Err("INTERNAL_ERROR", "cannot prepare local approval key"))
			return
		}
	}
	id := protocol.ID("pair_")
	device := protocol.ID("device_")
	var raw [5]byte
	rand.Read(raw[:])
	code := base32.StdEncoding.EncodeToString(raw[:])
	code = code[:4] + "-" + code[4:]
	s.pairings[id] = &consumerPairing{deviceHash: secretDigest(device), userCode: code, expires: now.Add(pairingLifetime)}
	writeJSON(w, 201, map[string]any{"id": id, "user_code": code, "device_code": device, "verification_path": "/pair/" + id, "expires_in": int(pairingLifetime.Seconds())})
}

func (s *Server) activePairing(id string) *consumerPairing {
	p := s.pairings[id]
	if p == nil || !time.Now().Before(p.expires) {
		return nil
	}
	return p
}

func pairingGone(w http.ResponseWriter) {
	writeError(w, 410, "", protocol.Err("PAIRING_EXPIRED", "pairing is expired or unknown; start again"))
}

func (s *Server) pairingForm(w http.ResponseWriter, r *http.Request) {
	if !s.pairingTransport(w, r) {
		return
	}
	s.mu.RLock()
	exists := s.activePairing(r.PathValue("id")) != nil
	s.mu.RUnlock()
	if !exists {
		pairingGone(w)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	_, _ = w.Write(pairingPage)
}

func (s *Server) pairingScopes(w http.ResponseWriter, r *http.Request) {
	if !s.approvalAuth(w, r) {
		return
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.activePairing(r.PathValue("id")) == nil {
		pairingGone(w)
		return
	}
	privateIDs, publicIDs := []string{}, []string{}
	for _, id := range keys(s.state.Services) {
		if s.state.WorkspaceHosts[id] != "" {
			continue
		}
		if s.state.Services[id].Access.CredentialEnv == "" {
			publicIDs = append(publicIDs, id)
		} else {
			privateIDs = append(privateIDs, id)
		}
	}
	writeJSON(w, 200, map[string]any{"services": privateIDs, "public_services": publicIDs, "workspaces": true})
}

func (s *Server) approvePairing(w http.ResponseWriter, r *http.Request) {
	if !s.approvalAuth(w, r) {
		return
	}
	var req struct {
		UserCode   string   `json:"user_code"`
		Services   []string `json:"services"`
		Workspaces bool     `json:"workspaces"`
	}
	if readJSON(w, r, &req) != nil || (len(req.Services) == 0 && !req.Workspaces) {
		writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "provide the user code and select at least one service"))
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.activePairing(r.PathValue("id"))
	if p == nil {
		pairingGone(w)
		return
	}
	if subtle.ConstantTimeCompare([]byte(p.userCode), []byte(strings.ToUpper(strings.TrimSpace(req.UserCode)))) != 1 {
		writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "user code does not match"))
		return
	}
	if p.issued != "" {
		writeError(w, 409, "", protocol.Err("PAIRING_APPROVED", "pairing was already approved"))
		return
	}
	grant := consumerGrant{ID: protocol.ID("grant_"), Services: map[string]Access{}, Workspaces: req.Workspaces}
	for _, id := range req.Services {
		svc, ok := s.state.Services[id]
		if !ok || s.state.WorkspaceHosts[id] != "" {
			writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "unknown service"))
			return
		}
		if svc.Access.CredentialEnv == "" {
			continue
		}
		grant.Services[id] = svc.Access
	}
	if len(grant.Services) == 0 && !grant.Workspaces {
		writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "select at least one protected service"))
		return
	}
	bearer := protocol.ID(pairedPrefix)
	next := cloneState(s.state)
	if next.ConsumerGrants == nil {
		next.ConsumerGrants = make(map[string]consumerGrant)
	}
	next.ConsumerGrants[secretDigest(bearer)] = grant
	if err := writeState(s.cfg.Server.DataFile, next); err != nil {
		writeError(w, 500, "", protocol.Err("INTERNAL_ERROR", "cannot persist consumer authorization"))
		return
	}
	s.state = next
	if grant.Workspaces {
		s.workspaceChangedLocked()
	}
	p.issued = bearer
	writeJSON(w, 200, map[string]any{"grant_id": grant.ID})
}

func (s *Server) exchangePairing(w http.ResponseWriter, r *http.Request) {
	if !s.pairingTransport(w, r) {
		return
	}
	var req struct {
		DeviceCode string `json:"device_code"`
	}
	if readJSON(w, r, &req) != nil || req.DeviceCode == "" {
		writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "device code required"))
		return
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	p := s.activePairing(r.PathValue("id"))
	if p == nil {
		pairingGone(w)
		return
	}
	if subtle.ConstantTimeCompare([]byte(p.deviceHash), []byte(secretDigest(req.DeviceCode))) != 1 {
		writeError(w, 401, "", protocol.Err("UNAUTHENTICATED", "invalid device code"))
		return
	}
	if p.issued == "" {
		writeJSON(w, 202, map[string]string{"status": "pending"})
		return
	}
	if _, ok := s.state.ConsumerGrants[secretDigest(p.issued)]; !ok {
		pairingGone(w)
		return
	}
	writeJSON(w, 200, map[string]string{"access_token": p.issued, "token_type": "Bearer"})
}

func (s *Server) manageGrants(w http.ResponseWriter, r *http.Request) {
	if !s.approvalAuth(w, r) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Method == http.MethodGet {
		grants := []map[string]any{}
		for _, digest := range keys(s.state.ConsumerGrants) {
			g := s.state.ConsumerGrants[digest]
			grants = append(grants, map[string]any{"id": g.ID, "services": keys(g.Services), "workspaces": g.Workspaces})
		}
		writeJSON(w, 200, map[string]any{"grants": grants})
		return
	}
	id := r.PathValue("grant")
	for digest, g := range s.state.ConsumerGrants {
		if g.ID != id {
			continue
		}
		next := cloneState(s.state)
		delete(next.ConsumerGrants, digest)
		if err := writeState(s.cfg.Server.DataFile, next); err != nil {
			writeError(w, 500, "", protocol.Err("INTERNAL_ERROR", "cannot revoke grant"))
			return
		}
		s.state = next
		if g.Workspaces {
			s.workspaceChangedLocked()
		}
		w.WriteHeader(204)
		return
	}
	writeError(w, 404, "", protocol.Err("NOT_FOUND", "unknown grant"))
}
