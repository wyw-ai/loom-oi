package oic

import (
	"context"
	"slices"
	"time"
)

// An App's ready handshake is not proof of its managed workers or aggregate
// publications. Capture only children that were actually running. Never
// restart a deleted or intentionally stopped child from the management path.
type childRecovery struct {
	name, manager, pkg string
	publications       []string
	peer               *connection
}

func (h *Host) recoveryChecksLocked(ctx context.Context, managers []string) []childRecovery {
	var checks []childRecovery
	for id, a := range h.apps {
		if a.delegatedBy == "" || !slices.Contains(managers, a.delegatedBy) || !statusOf(a).Ready {
			continue
		}
		c := childRecovery{name: id, manager: a.delegatedBy, pkg: statusOf(a).Package, peer: origin(ctx)}
		if manager := h.apps[c.manager]; manager != nil {
			refs := manager.publishedIDs
			if c.peer != nil {
				refs = c.peer.published
			}
			for ref, pub := range manager.publications {
				if refs[ref] != c.manager {
					continue
				}
				for _, member := range pub.Members {
					if member.App == id {
						c.publications = append(c.publications, ref)
						break
					}
				}
			}
		}
		checks = append(checks, c)
	}
	return checks
}

func (h *Host) childRestoredLocked(c childRecovery) bool {
	a, manager := h.apps[c.name], h.apps[c.manager]
	if a == nil || manager == nil || a.delegatedBy != c.manager || !statusOf(manager).Ready {
		return false
	}
	status := statusOf(a)
	if !status.Ready || status.Package != c.pkg {
		return false
	}
	refs := manager.publishedIDs
	if c.peer != nil {
		if h.peers[c.peer.profile.Name] != c.peer || c.peer.confirmed[c.name].app != a || c.peer.confirmed[c.manager] != (appSnapshot{manager, manager.publication}) {
			return false
		}
		refs = c.peer.published
	}
	for _, ref := range c.publications {
		if refs[ref] != c.manager {
			return false
		}
		member := false
		for _, m := range manager.publications[ref].Members {
			if m.App == c.name {
				member = true
				break
			}
		}
		if !member {
			return false
		}
	}
	return true
}

func (h *Host) observeRecovery(ctx context.Context, checks []childRecovery) map[string]any {
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		pending := []string{}
		h.mu.RLock()
		for _, c := range checks {
			if !h.childRestoredLocked(c) {
				pending = append(pending, c.name)
			}
		}
		h.mu.RUnlock()
		if len(pending) == 0 {
			return map[string]any{"status": "ready", "verified_children": len(checks), "pending": pending}
		}
		select {
		case <-ticker.C:
			continue
		case <-ctx.Done():
		case <-h.ctx.Done():
		case <-timer.C:
		}
		slices.Sort(pending)
		return map[string]any{"status": "pending", "verified_children": len(checks) - len(pending), "pending": pending}
	}
}

// This observer never changes a running installation. A late or missing
// child warrants investigation, not a blind restart of the restored ones.
func (h *Host) checkAutomaticRecovery(name, digest string, checks []childRecovery) {
	if h.observeRecovery(h.ctx, checks)["status"] == "ready" || h.ctx.Err() != nil {
		return
	}
	h.lifecycle.Lock()
	defer h.lifecycle.Unlock()
	p, ok := h.device.rootPackage(name)
	if !ok || p.SHA256 != digest {
		return
	}
	u := h.device.updateFor(name)
	u.Status, u.Reason = "blocked", "recovery_pending"
	_ = h.change(func(d *deviceState) { d.Updates[name] = u })
}
