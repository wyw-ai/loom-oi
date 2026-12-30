package oic

import (
	"context"
	"errors"
	"maps"
	"runtime"
	"slices"
	"strings"
	"time"
)

// Only a root installation has a policy and a rollback slot. A member's
// version and binary can legitimately stay the same across Bundle releases.
type releaseRef struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}
type packageUpdate struct {
	Policy     string         `json:"policy"`
	Status     string         `json:"status"`
	Reason     string         `json:"reason,omitempty"`
	Latest     *releaseRef    `json:"latest,omitempty"`
	CheckedAt  string         `json:"checked_at,omitempty"`
	Previous   *devicePackage `json:"previous,omitempty"` // private cache receipt, never sent directly
	Operator   string         `json:"operator,omitempty"`
	Held       string         `json:"held,omitempty"`
	HoldReason string         `json:"hold_reason,omitempty"`
}

func (u packageUpdate) view() map[string]any {
	out := map[string]any{"policy": u.Policy, "status": u.Status}
	if u.Reason != "" {
		out["reason"] = u.Reason
	}
	if u.CheckedAt != "" {
		out["checked_at"] = u.CheckedAt
	}
	if u.Latest != nil {
		out["latest"] = *u.Latest
	}
	if p := u.Previous; p != nil {
		out["previous"] = releaseRef{p.Version, p.SHA256}
	}
	return out
}

func (d deviceState) rootPackage(name string) (devicePackage, bool) {
	if id, bundle := strings.CutPrefix(name, "bundle:"); bundle {
		p, ok := d.Plans[d.BundlePlans[id]]
		return devicePackage{Name: name, Owner: p.Actor, Registry: p.Registry, Version: p.Version, SHA256: p.SHA256, Tree: p.Tree, Source: p.Source}, ok
	}
	p, ok := d.Packages[name]
	if p.Registry != nil && p.Registry.Kind == "bundle" {
		return devicePackage{}, false
	}
	for _, members := range d.Bundles {
		if slices.Contains(members, name) {
			return devicePackage{}, false
		}
	}
	return p, ok
}
func (d deviceState) updateTargets() []string {
	names := []string{}
	for name := range d.Packages {
		if p, ok := d.rootPackage(name); ok && p.Registry != nil {
			names = append(names, name)
		}
	}
	for id, key := range d.BundlePlans {
		if d.Plans[key].Registry != nil {
			names = append(names, "bundle:"+id)
		}
	}
	slices.Sort(names)
	return names
}

func (d deviceState) updateFor(name string) packageUpdate {
	u := d.Updates[name]
	if u.Policy == "" {
		u.Policy = "notify"
	}
	if u.Status == "" {
		u.Status = "unchecked"
	}
	return u
}

func (h *Host) attachUpdate(ctx context.Context, actor, name string, view map[string]any) {
	p, ok := h.device.rootPackage(name)
	if !ok || p.Registry == nil {
		return
	}
	if allowed, _ := h.operatorPackage(ctx, actor, name); !allowed {
		return
	}
	view["update"] = h.device.updateFor(name).view()
}

func (h *Host) setUpdatePolicy(ctx context.Context, actor, name, policy string) (any, error) {
	if policy != "notify" && policy != "manual" && policy != "idle" {
		return nil, argumentError("policy", "expected manual, notify or idle")
	}
	p, ok := h.device.rootPackage(name)
	if !ok || p.Registry == nil {
		return nil, errors.New("select an installed Registry App or bundle:<id>, not a member")
	}
	if policy == "idle" && (!h.registrySources(ctx)[p.Registry.Name].matches(p.Registry) || p.Owner != "local" && p.Owner != actor) {
		return nil, errors.New("enable idle updates using the original owner and connected Registry")
	}
	u := h.device.updateFor(name)
	u.Policy, u.Operator = policy, ""
	if policy == "idle" {
		u.Operator = actor
	}
	if err := h.change(func(d *deviceState) { d.Updates[name] = u }); err != nil {
		return nil, err
	}
	return map[string]any{"name": name, "update": u.view()}, nil
}

func sameDistribution(r, s *RegistryOrigin) bool {
	return r != nil && s != nil && r.Name == s.Name && r.Instance == s.Instance && r.Endpoint == s.Endpoint && r.Binding == s.Binding && r.Publisher == s.Publisher && r.Package == s.Package && r.Kind == s.Kind
}

// Commit the rollback reference in the very same state write as the new
// installation. Never transfer a policy to another owner, publisher or source.
func (d *deviceState) recordReplacement(plan installPlan) {
	if !plan.Upgrade {
		return
	}
	name := plan.Packages[0].Name
	if plan.Bundle != "" {
		name = "bundle:" + plan.Bundle
	}
	p, ok := d.rootPackage(name)
	r, s := p.Registry, plan.Registry
	if !ok || p.Owner != plan.Actor || !sameDistribution(r, s) {
		delete(d.Updates, name)
		return
	}
	if plan.SHA256 == p.SHA256 {
		return
	}
	u := d.updateFor(name)
	// Keep only provenance and immutable tree identity, not the old configuration.
	u.Previous = &devicePackage{Name: name, Version: p.Version, Source: p.Source, SHA256: p.SHA256, Tree: p.Tree, Registry: r}
	u.Held, u.HoldReason = "", ""
	old, okOld := numericRelease(p.Version)
	next, okNext := numericRelease(plan.Version)
	if okOld && okNext && slices.Compare(next[:], old[:]) < 0 {
		u.Held, u.HoldReason = p.SHA256, "rollback_held"
	}
	if u.Latest != nil && u.Latest.SHA256 == plan.SHA256 {
		u.Status, u.Reason = "current", ""
	} else {
		u.Status, u.Reason, u.Latest, u.CheckedAt = "unchecked", u.HoldReason, nil, ""
	}
	d.Updates[name] = u
}

func (u *packageUpdate) compare(p devicePackage, candidate map[string]any, err error) {
	u.CheckedAt = time.Now().UTC().Format(time.RFC3339)
	u.Latest = nil
	if err != nil {
		u.Status, u.Reason = "unavailable", "registry_check_failed"
		return
	}
	v := releaseRef{str(candidate, "version"), strings.ToLower(str(candidate, "sha256"))}
	u.Latest = &v
	old, a := numericRelease(p.Version)
	next, b := numericRelease(v.Version)
	switch {
	case !a || !b:
		u.Status, u.Reason = "blocked", "explicit_version_required"
	case old == next && !strings.EqualFold(p.SHA256, v.SHA256):
		u.Status, u.Reason = "blocked", "same_version_digest_changed"
	case slices.Compare(next[:], old[:]) < 0:
		u.Status, u.Reason = "blocked", "installed_version_newer"
	case old == next:
		u.Status, u.Reason = "current", ""
	case u.Held == v.SHA256:
		u.Status, u.Reason = "available", u.HoldReason
		if u.HoldReason != "rollback_held" {
			u.Status = "failed"
		}
	default:
		u.Status, u.Reason = "available", ""
	}
}

func (h *Host) checkRelease(ctx context.Context, src registrySource, p devicePackage, u packageUpdate) packageUpdate {
	r := p.Registry
	if !src.matches(r) || src.peer == nil && !h.registryRefAllowed(src.name, r.InstanceRef) {
		u.Status, u.Reason, u.Latest, u.CheckedAt = "unavailable", "original_registry_unavailable", nil, time.Now().UTC().Format(time.RFC3339)
		return u
	}
	release, err := h.latestRelease(ctx, src, map[string]any{"kind": r.Kind, "publisher": r.Publisher, "name": r.Package, "platform": runtime.GOOS, "arch": runtime.GOARCH})
	u.compare(p, release, err)
	return u
}

func (h *Host) refreshUpdates(ctx context.Context, actor, name string) error {
	if actor != "local" && deviceGrantFor(ctx) == nil {
		return errors.New("check_updates requires device management")
	}
	changes := map[string]packageUpdate{}
	sources := h.registrySources(ctx)
	for _, target := range h.device.updateTargets() {
		if name != "" && name != target {
			continue
		}
		if ok, _ := h.operatorPackage(ctx, actor, target); !ok {
			continue
		}
		p, _ := h.device.rootPackage(target)
		changes[target] = h.checkRelease(ctx, sources[p.Registry.Name], p, h.device.updateFor(target))
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	if len(changes) == 0 {
		if name != "" {
			return errors.New("no managed Registry package or Bundle for this name")
		}
		return nil
	}
	return h.change(func(d *deviceState) { maps.Copy(d.Updates, changes) })
}

// The regular list is a local snapshot. Only explicit checks and this loop
// contact Registries. Never hold the lifecycle lock across background polling.
func (h *Host) watchUpdates() {
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-h.ctx.Done():
			return
		case <-timer.C:
			h.lifecycle.Lock()
			names := h.device.updateTargets()
			h.lifecycle.Unlock()
			for _, name := range names {
				if h.ctx.Err() != nil {
					return
				}
				h.pollUpdate(name)
			}
			timer.Reset(time.Minute)
		}
	}
}
func (h *Host) pollUpdate(name string) {
	h.lifecycle.Lock()
	p, ok := h.device.rootPackage(name)
	u := h.device.updateFor(name)
	if !ok || p.Registry == nil || u.Policy == "manual" {
		h.lifecycle.Unlock()
		return
	}
	src := h.registrySources(h.ctx)[p.Registry.Name]
	last, _ := time.Parse(time.RFC3339, u.CheckedAt)
	interval := 30 * time.Minute
	if u.Status == "unavailable" {
		interval = 5 * time.Minute
	}
	pending := u.Policy == "idle" && u.Status == "available" && u.Latest != nil && u.Held != u.Latest.SHA256
	if !pending && time.Since(last) < interval {
		h.lifecycle.Unlock()
		return
	}
	h.lifecycle.Unlock()
	ctx, cancel := context.WithTimeout(h.ctx, 20*time.Second)
	defer cancel()
	result := h.checkRelease(ctx, src, p, u)
	h.lifecycle.Lock()
	defer h.lifecycle.Unlock()
	current, ok := h.device.rootPackage(name)
	if !ok || h.ctx.Err() != nil || current.Registry != p.Registry || current.SHA256 != p.SHA256 || h.device.updateFor(name) != u {
		return
	}
	if result.Status == "available" && result.Policy == "idle" && result.Held != result.Latest.SHA256 {
		h.applyIdle(name, p, &result)
	}
	if cur, _ := h.device.rootPackage(name); cur.SHA256 == p.SHA256 {
		// A failed write leaves the previous valid receipt and policy intact.
		_ = h.change(func(d *deviceState) { d.Updates[name] = result })
	}
}

type idleUpdateKey struct{}

func (h *Host) applyIdle(name string, p devicePackage, u *packageUpdate) {
	ctx, cancel := context.WithTimeout(h.ctx, 2*time.Minute)
	defer cancel()
	ctx = context.WithValue(ctx, idleUpdateKey{}, true)
	actor := u.Operator
	if actor != "local" {
		peer := h.registrySources(ctx)[p.Registry.Name].peer
		if peer == nil || peer.profile.AppManagement == nil || actor != deviceOperatorID(peer.profile) {
			u.Status, u.Reason = "blocked", "operator_unavailable"
			return
		}
		ctx = context.WithValue(ctx, originKey{}, peer)
		ok, local := h.operatorPackage(ctx, actor, name)
		if !ok {
			u.Status, u.Reason = "blocked", "operator_unavailable"
			return
		}
		if local {
			actor = "local"
		}
	}
	if actor != p.Owner {
		u.Status, u.Reason = "blocked", "owner_changed"
		return
	}
	// Skip even staging the download when there is work to drain. The
	// final check under the dispatch lock still covers newly arrived work.
	var targets []string
	for id, i := range h.device.Instances {
		if i.Package == name || i.Bundle != "" && "bundle:"+i.Bundle == name {
			targets = append(targets, id)
		}
	}
	h.mu.RLock()
	busy := h.busyLocked(targets, true)
	h.mu.RUnlock()
	if len(busy) > 0 {
		u.Reason = "busy"
		return
	}
	in := map[string]any{"name": name, "version": u.Latest.Version, "sha256": u.Latest.SHA256, "restart": true}
	defer h.collectArtifacts()
	// Suppress repeated attempts across restarts even if the machine loses
	// power during activation. A busy host never consumes this attempt.
	u.Held, u.HoldReason = u.Latest.SHA256, "automatic_upgrade_failed"
	u.Status, u.Reason = "failed", u.HoldReason
	if err := h.change(func(d *deviceState) { d.Updates[name] = *u }); err != nil {
		return
	}
	result, err := h.upgrade(ctx, actor, name, in)
	if err != nil {
		if errors.Is(err, errUpgradeBusy) {
			u.Status, u.Reason, u.Held, u.HoldReason = "available", "busy", "", ""
		}
		return
	}
	h.forgetUpgrades(name)
	if checks, ok := result.(map[string]any)["recovery"].([]childRecovery); ok {
		go h.checkAutomaticRecovery(name, u.Latest.SHA256, checks)
	}
}

func deviceOperatorID(p ConnectionConfig) string {
	return hashValue([]string{p.key(), p.ChannelID, "oic-" + p.ChannelID, "device:" + p.ChannelID})
}
