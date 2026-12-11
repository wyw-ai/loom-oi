package ois

import (
	"strings"
	"testing"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestProjectMigrationNeedsAnExplicitVerifiedBinding(t *testing.T) {
	const host = "linux-151"
	const oldID = "ra-workspace-linux-151"
	const token = "workspace-secret"
	for _, tc := range []struct {
		name                                                 string
		shortRecord, alterHash, otherRef, omitClaim, migrate bool
	}{
		{name: "verified", migrate: true},
		{name: "previous OIS state", shortRecord: true, migrate: true},
		{name: "same prefix but different full hash", alterHash: true},
		{name: "known binding for a different project", otherRef: true},
		{name: "new workspace on same host", omitClaim: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := managedFixture(t)
			legacy := managedApps("default", "prior", false)
			legacy[0].App, legacy[1].App = "filesystem", "shell"
			ch := f.connectWithApps(host, legacy)
			if row := catalogByID(t, f, token)[oldID]; row == nil {
				t.Fatal("missing legacy registration")
			}
			if tc.shortRecord {
				// Older snapshots retained the verified members, no full root hash.
				f.s.mu.Lock()
				f.s.state.LegacyBindings = nil
				f.s.mu.Unlock()
			}
			a := workspaceMemberApp("ws_a", "filesystem", "read_file")
			if !tc.omitClaim {
				a.Workspace.LegacyRootID = secretDigest("prior")
				a.Workspace.LegacyProject = "default"
			}
			if tc.alterHash {
				a.Workspace.LegacyRootID = a.Workspace.LegacyRootID[:12] + strings.Repeat("0", 52)
			}
			if tc.otherRef {
				a.Workspace.LegacyProject = "other"
			}
			updateApps(t, ch, append(legacy, workspaceManagerApp(), a))
			services := catalogByID(t, f, token)
			row := services[projectID("ws_a")]
			if row == nil {
				t.Fatal("missing new execution service")
			}
			if !tc.migrate {
				if row["legacy_service"] != nil || services[oldID] == nil {
					t.Fatal("unverified claim replaced legacy service", services)
				}
				return
			}
			if len(services) != 1 || row["legacy_service"] != oldID || row["legacy_workspace_ref"] != host+".default" {
				t.Fatal("missing migration or duplicate service", services)
			}
			a.Workspace.Name = "Renamed"
			updateApps(t, ch, []protocol.AppInfo{workspaceManagerApp(), a})
			if row := catalogByID(t, f, token)[projectID("ws_a")]; row["legacy_service"] != oldID {
				t.Fatal("display-only edit lost the migration", row)
			}
			// A changed environment retires the alias even if the same
			// workspace is later switched back to the original directory.
			a.Workspace.LegacyRootID, a.Workspace.LegacyProject = "", ""
			updateApps(t, ch, []protocol.AppInfo{workspaceManagerApp(), a})
			if row := catalogByID(t, f, token)[projectID("ws_a")]; row["legacy_service"] != nil {
				t.Fatal("environment change reused the migration", row)
			}
			a.Workspace.LegacyRootID, a.Workspace.LegacyProject = secretDigest("prior"), "default"
			updateApps(t, ch, []protocol.AppInfo{workspaceManagerApp(), a})
			if row := catalogByID(t, f, token)[projectID("ws_a")]; row["legacy_service"] != nil {
				t.Fatal("retired migration fell back to the previous directory", row)
			}
			// The alias belongs to the original workspace even after deletion.
			updateApps(t, ch, []protocol.AppInfo{workspaceManagerApp()})
			b := workspaceMemberApp("ws_b", "filesystem", "read_file")
			b.Workspace.LegacyRootID, b.Workspace.LegacyProject = a.Workspace.LegacyRootID, a.Workspace.LegacyProject
			updateApps(t, ch, []protocol.AppInfo{workspaceManagerApp(), b})
			if got := catalogByID(t, f, token)[projectID("ws_b")]; got == nil || got["legacy_service"] != nil {
				t.Fatal("migration was reused", got)
			}
		})
	}
}
