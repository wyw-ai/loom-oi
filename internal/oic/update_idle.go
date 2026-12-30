package oic

import (
	"errors"
	"maps"
	"slices"
	"time"
)

var errUpgradeBusy = errors.New("upgrade deferred: busy instances")

// Version is release metadata. Keep all capability and directory fields,
// including any future contract extension, in the comparison.
func updateContracts(p devicePackage) string {
	contracts := maps.Clone(p.Contracts)
	if workspace, ok := contracts["workspace"].(map[string]any); ok {
		normalized := maps.Clone(workspace)
		delete(normalized, "version")
		contracts["workspace"] = normalized
	}
	return hashValue(contracts)
}

// An idle policy permits a new implementation of the original installation,
// not new members, owners, external grants, or extra public capabilities.
func (h *Host) checkIdlePlan(p installPlan) error {
	if p.Registry == nil || p.Registry.Deprecated {
		return errors.New("idle updates require a current Registry release")
	}
	if p.Bundle != "" && len(h.device.Bundles[p.Bundle]) != len(p.Packages) {
		return errors.New("review changed Bundle membership")
	}
	for _, next := range p.Packages {
		if p.Bundle != "" && !slices.Contains(h.device.Bundles[p.Bundle], next.Name) {
			return errors.New("review changed Bundle membership")
		}
		old := h.device.Packages[next.Name]
		if old.Registry == nil || old.Owner != p.Actor || !sameDistribution(old.Registry, p.Registry) {
			return errors.New("review changed package ownership")
		}
		if !slices.Equal(old.Actions, next.Actions) || updateContracts(old) != updateContracts(next) || hashValue(old.Exports) != hashValue(next.Exports) {
			return errors.New("review changed actions, contracts or exports")
		}
	}
	for _, i := range h.device.Instances {
		if i.Rollout != nil && slices.ContainsFunc(p.Packages, func(pkg devicePackage) bool { return i.Package == pkg.Name }) {
			return errors.New("use app rollout to update a replicated instance")
		}
	}
	return nil
}

// Caller holds Host.mu throughout the review and, for a commit, removal
// from the dispatch map. Include delegated workers and execution leases.
func (h *Host) busyLocked(names []string, automatic bool) []string {
	busy := []string{}
	for name, a := range h.apps {
		if !slices.Contains(names, name) && !slices.Contains(names, a.delegatedBy) {
			continue
		}
		if h.appBusyLocked(a, automatic) {
			busy = append(busy, name)
		}
	}
	slices.Sort(busy)
	return busy
}
func (h *Host) appBusyLocked(a *loadedApp, automatic bool) bool {
	if a.pool != nil {
		return true
	}
	for _, r := range h.calls {
		if r.app == a && (r.finished.IsZero() || automatic && time.Since(r.finished) < time.Minute) {
			return true
		}
	}
	for _, w := range a.workers {
		w.mu.Lock()
		active := len(w.active) > 0 || len(w.pending) > 0 || w.events.Load() > 0
		w.mu.Unlock()
		if active || w.group != nil && w.alive.Load() && w.group.HasChildren() {
			return true
		}
		for _, p := range h.peers {
			s := &p.executions
			s.mu.Lock()
			for _, op := range s.ops {
				if op.controller == w || op.device == w {
					s.mu.Unlock()
					return true
				}
			}
			s.mu.Unlock()
		}
	}
	return false
}
