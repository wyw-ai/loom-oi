package oic

import (
	"context"
	"errors"
	"slices"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// A publication is an explicit part of a single operator's install plan.
// Keep the exact static Action set on the instance. A manifest may narrow
// the set; dynamic registrations and later upgrades must not widen it.
func (h *Host) approveDeviceService(ctx context.Context, plan *installPlan) error {
	if plan.Upgrade || len(plan.Packages) != 1 || len(plan.Instances) != 1 ||
		!h.operatorArtifact(ctx, plan.Registry, plan.Source, plan.SHA256) {
		return errors.New("publishing requires a trusted device installation with one new instance")
	}
	pkg, i := plan.Packages[0], &plan.Instances[0]
	if pkg.Contracts["workspace"] != nil || pkg.Name == "oic" || reservedApp(pkg.Name) ||
		i.Delegation != nil || h.config.Management.InstanceManagers[i.Name].Package != "" ||
		i.Name == "workspace-manager" || i.Owner != operatorID(origin(ctx).profile) {
		return errors.New("device publication cannot grant management or workspace access")
	}
	actions := pkg.Actions
	if i.Exports != nil {
		actions = i.Exports.Actions
	}
	if len(actions) == 0 {
		return errors.New("no static actions to publish")
	}
	i.DevicePublisher = plan.Registry.Publisher
	i.Exports = &protocol.AppExports{Name: protocol.DeviceInstanceRef(plan.Host, i.Name), Actions: slices.Clone(actions)}
	i.Revision = hashValue(*i)
	return nil
}

// Granting the consumer access can follow an already completed install.
// Re-advertise the exact running entry during this issuer request so OIS can
// match its pending approval. Never recreate or restart a stopped instance.
func (h *Host) refreshDevicePublication(ctx context.Context, p *installPlan) error {
	if deviceGrantFor(ctx) == nil || len(p.Instances) != 1 || p.Instances[0].DevicePublisher == "" {
		return nil
	}
	if err := h.recheckOperatorInstall(ctx, p); err != nil {
		return err
	}
	i := p.Instances[0]
	current := h.device.Instances[i.Name]
	if !current.Desired || current.Owner != p.Actor || current.DevicePublisher != i.DevicePublisher ||
		current.Package != i.Package || current.Bundle != p.Bundle || current.Exports == nil ||
		hashValue(current.Exports) != hashValue(i.Exports) || h.device.Packages[i.Package].SHA256 != p.SHA256 {
		return errors.New("installed device entry is stopped or has changed")
	}
	h.mu.Lock()
	a := h.apps[i.Name]
	if a == nil || !statusOf(a).Ready || a.deviceOperator != p.Actor {
		h.mu.Unlock()
		return errors.New("installed device entry is unavailable")
	}
	ack := h.markChangedLocked(a)
	h.mu.Unlock()
	// Only this device operator's connection can see the entry.
	h.registration.Lock()
	h.registerPeer(origin(ctx))
	h.registration.Unlock()
	if !h.waitPublication(ctx, i.Name, current.Exports.Name, ack) {
		return errors.New("could not confirm the running device entry")
	}
	return nil
}

func operatorID(p ConnectionConfig) string {
	return hashValue([]string{p.key(), p.ChannelID, "oic-" + p.ChannelID, "device:" + p.ChannelID})
}

func (a *loadedApp) operatorAllows(profile ConnectionConfig, action string) bool {
	if a.devicePublisher == "" {
		return true
	}
	s := a.spec.definition.Exports
	return profile.AppManagement != nil && profile.AppManagement.Publisher == a.devicePublisher &&
		a.deviceOperator == operatorID(profile) && s != nil && (action == "" || slices.Contains(s.Actions, action))
}

func (i deviceInstance) checkDeviceUpgrade(next devicePackage) error {
	if next.Registry == nil || next.Registry.Publisher != i.DevicePublisher ||
		(i.Bundle == "" && next.Registry.Kind != "app") || (i.Bundle != "" && (next.Registry.Kind != "bundle" || next.Registry.Package != i.Bundle || next.Registry.EntryApp != i.Package)) ||
		next.Name != i.Package || next.Contracts["workspace"] != nil || i.Exports == nil {
		return errors.New("device instance source changed")
	}
	for _, name := range i.Exports.Actions {
		if !slices.Contains(next.Actions, name) || next.Exports != nil && !slices.Contains(next.Exports.Actions, name) {
			return errors.New("new package does not implement the approved device Service")
		}
	}
	return nil
}
