package ois

import (
	"strings"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// Legacy catalogs used a project reference under one Service per Host. Retain
// the full binding on refresh so an upgraded OIC can prove continuity after
// the old instances have already stopped.
type legacyWorkspaceBinding struct {
	Channel string `json:"channel"`
	RootID  string `json:"root_id"`
}

func (state *persisted) migratedWorkspace(service, ref string) bool {
	for _, p := range state.WorkspacePublications {
		if p.LegacyService == service && p.LegacyRef == ref {
			return true
		}
	}
	return false
}

func (s *Server) associateLegacyLocked(state *persisted, host string, pub *workspacePublication, role protocol.WorkspaceRole) bool {
	if !rootHash.MatchString(role.LegacyRootID) || !validID(role.LegacyProject) || len(role.LegacyProject) > 64 {
		return false
	}
	id := s.workspaceServiceID(host)
	if state.WorkspaceHosts[id] == "" {
		return true // Fresh installation, no legacy binding to publish.
	}
	if state.WorkspaceHosts[id] != host {
		return false
	}
	if _, dedicated := state.WorkspacePublications[id]; dedicated {
		return false
	}
	ref := hostAlias(host)
	if s.cfg.Workspaces.HostProjects[host] != role.LegacyProject {
		ref += "." + role.LegacyProject
	}
	for _, p := range state.WorkspacePublications {
		if p.LegacyService == id && p.LegacyRef == ref {
			if p.LegacyInactive || p.WorkspaceID != pub.WorkspaceID || p.LegacyRootID != role.LegacyRootID || p.Channel != pub.Channel {
				return false
			}
			pub.LegacyService, pub.LegacyRef, pub.LegacyRootID = id, ref, role.LegacyRootID
			return true
		}
	}
	if old, ok := state.LegacyBindings[id+"/"+ref]; ok {
		if old.Channel != pub.Channel || old.RootID != role.LegacyRootID {
			return false
		}
	} else {
		for key := range state.LegacyBindings {
			if strings.HasPrefix(key, id+"/") {
				return false // Known full bindings, but none for this reference.
			}
		}
		// Before full hashes were persisted, only the verified channel and
		// derived member suffix survived. Accept an explicit bootstrap claim
		// only for a complete pair of the original official packages.
		for _, pkg := range []struct{ code, role string }{{"filesystem", "files"}, {"shell", "terminal"}} {
			for _, action := range workspaceActions[pkg.role] {
				found := false
				for _, member := range state.Services[id].Actions {
					if member.Source == (Source{Channel: pub.Channel, App: pkg.code, Action: action}) && member.Name == action+"__"+role.LegacyRootID[:12] {
						found = true
						break
					}
				}
				if !found {
					return false
				}
			}
		}
	}
	pub.LegacyService, pub.LegacyRef, pub.LegacyRootID = id, ref, role.LegacyRootID
	return true
}
