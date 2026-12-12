package ois

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// Initialize writes only new files. Re-running init validates the existing
// configuration; a typo or a missing credential must never reset a deployment.
func Initialize(path string) (bool, error) {
	if _, err := os.Lstat(path); err == nil {
		_, err = loadConfig(path)
		return false, err
	} else if !os.IsNotExist(err) {
		return false, err
	}
	dir := filepath.Join(filepath.Dir(path), ".ois")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return false, err
	}
	if st, err := os.Lstat(dir); err != nil || !st.IsDir() {
		return false, errors.New("invalid OIS state directory")
	}
	key := filepath.Join(dir, "admin.key")
	// Do not silently replace a missing deployment configuration.
	for _, state := range []string{"ois-state.json", "ois-state.json.core.db"} {
		if _, err := os.Lstat(filepath.Join(dir, state)); !os.IsNotExist(err) {
			return false, errors.New("found OIS state without a configuration; restore the original configuration")
		}
	}
	f, err := createPairingKeyFile(key)
	if err != nil {
		return false, err
	}
	_, err = f.WriteString(protocol.ID("oi_admin_") + "\n")
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		os.Remove(key)
		return false, errors.Join(err, closeErr)
	}
	f, err = os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		os.Remove(key)
		return false, err
	}
	_, err = f.WriteString("version: 1\nserver:\n  listen: 127.0.0.1:25100\n  data_file: .ois/ois-state.json\nadmin:\n  token_file: .ois/admin.key\ncore:\n  local: true\n  realm: local\n  endpoint: ois\n")
	closeErr = f.Close()
	if err != nil || closeErr != nil {
		os.Remove(path)
		os.Remove(key)
		return false, errors.Join(err, closeErr)
	}
	return true, nil
}

func (n *nativeRuntime) touch(ctx context.Context) error {
	_, err := n.store.DB.ExecContext(ctx, "INSERT INTO loom_ois_instances(ns,id,seen) VALUES($1,$2,$3) ON CONFLICT(ns,id) DO UPDATE SET seen=excluded.seen", n.store.Namespace, n.instance, time.Now().UnixMilli())
	return err
}
func (n *nativeRuntime) presence(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			_ = n.touch(ctx)
		case <-ctx.Done():
			stop, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_, _ = n.store.DB.ExecContext(stop, "DELETE FROM loom_ois_instances WHERE ns=$1 AND id=$2", n.store.Namespace, n.instance)
			return
		}
	}
}
func (s *Server) deploymentView(w http.ResponseWriter, r *http.Request, p []string) {
	items := []map[string]any{}
	if p[0] == "pairings" {
		s.mu.RLock()
		for id, host := range s.hostPairings {
			if time.Now().Before(host.Expires) {
				items = append(items, map[string]any{"id": id, "kind": "host", "host_id": host.HostID, "name": host.Name, "expires_at": host.Expires, "approved": host.Approved, "rejected": host.Rejected})
			}
		}
		for id, consumer := range s.pairings {
			if time.Now().Before(consumer.expires) {
				items = append(items, map[string]any{"id": id, "kind": "consumer", "expires_at": consumer.expires, "approved": consumer.issued != ""})
			}
		}
		s.mu.RUnlock()
	} else if n := s.native; n != nil {
		rows, err := n.store.DB.QueryContext(r.Context(), "SELECT id,seen FROM loom_ois_instances WHERE ns=$1 AND seen>$2 ORDER BY id", n.store.Namespace, time.Now().Add(-20*time.Second).UnixMilli())
		if err != nil {
			writeError(w, 503, "", protocol.Err("UNAVAILABLE", "cannot inspect instances"))
			return
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var seen int64
			if err := rows.Scan(&id, &seen); err != nil {
				writeError(w, 503, "", protocol.Err("UNAVAILABLE", "cannot inspect instance"))
				return
			}
			items = append(items, map[string]any{"id": id, "last_seen": time.UnixMilli(seen).UTC(), "local": id == n.instance})
		}
		if rows.Err() != nil {
			writeError(w, 503, "", protocol.Err("UNAVAILABLE", "cannot inspect instances"))
			return
		}
	}
	if len(p) > 1 {
		for _, item := range items {
			if len(p) == 2 && item["id"] == p[1] {
				writeJSON(w, 200, item)
				return
			}
		}
		writeError(w, 404, "", protocol.Err("NOT_FOUND", "resource not found"))
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

func (s *Server) rejectPairing(w http.ResponseWriter, r *http.Request) {
	if !s.approvalAuth(w, r) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id := r.PathValue("id")
	prior := s.activePairing(id)
	if prior == nil || prior.issued != "" {
		pairingGone(w)
		return
	}
	delete(s.pairings, id)
	if err := s.savePairingLocked(); err != nil {
		s.pairings[id] = prior
		writeError(w, 503, "", protocol.Err("UNAVAILABLE", "cannot reject pairing"))
		return
	}
	writeJSON(w, 200, map[string]bool{"rejected": true})
}

// CreateSecretFile creates a new secret for the current owner only.
func CreateSecretFile(path string) (*os.File, error) { return createPairingKeyFile(path) }
