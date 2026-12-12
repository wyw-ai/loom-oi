package oic

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

func (h *Host) validateSettings(actor, pkg string, cfg map[string]any) error {
	if actor == "local" || strings.HasPrefix(actor, "manager:") {
		return nil
	}
	for key, value := range cfg {
		trusted, configured := h.config.AppConfig[pkg][key]
		if key != "oic_instance" && (slices.Contains(h.config.Management.InstanceFields[pkg], key) || configured && hashValue(trusted) == hashValue(value)) {
			continue
		}
		return fmt.Errorf("instance setting %q requires local approval", key)
	}
	return nil
}
func samePackage(a, b devicePackage) bool {
	return a.Name == b.Name && a.Version == b.Version && (a.Tree == b.Tree && a.Manifest == b.Manifest || a.Content != "" && a.Content == b.Content)
}
func (d *deviceState) dropReceipts(name, keep string) {
	for id, p := range d.Plans {
		if id != keep && p.Bundle == "" && len(p.Packages) == 1 && p.Packages[0].Name == name {
			delete(d.Plans, id)
			delete(d.Completed, id)
		}
	}
}
func (h *Host) uninstall(actor, name string) (any, error) {
	if id, isBundle := strings.CutPrefix(name, "bundle:"); isBundle {
		key := h.device.BundlePlans[id]
		if key == "" {
			return nil, errors.New("bundle not installed")
		}
		if actor != "local" && h.device.Plans[key].Actor != actor {
			return nil, errors.New("bundle belongs to another owner")
		}
		return map[string]any{"uninstalled": name, "retained_packages": h.device.Bundles[id]}, h.change(func(d *deviceState) {
			delete(d.Bundles, id)
			delete(d.BundlePlans, id)
			for key, p := range d.Plans {
				if p.Bundle == id {
					delete(d.Plans, key)
					delete(d.Completed, key)
				}
			}
		})
	}
	if refs := h.packageReferences(name); len(refs) > 0 {
		return nil, fmt.Errorf("package is still used by %s", strings.Join(refs, ", "))
	}
	p, installed := h.device.Packages[name]
	if !installed {
		return nil, errors.New("package not installed")
	}
	if actor != "local" && p.Owner != actor {
		return nil, errors.New("package belongs to another owner")
	}
	return map[string]any{"uninstalled": name}, h.change(func(d *deviceState) { delete(d.Packages, name); d.dropReceipts(name, "") })
}
func (h *Host) upgrade(ctx context.Context, actor, name string, in map[string]any) (any, error) {
	var source string
	var origin *RegistryOrigin
	if id, isBundle := strings.CutPrefix(name, "bundle:"); isBundle {
		previous, ok := h.device.Plans[h.device.BundlePlans[id]]
		if !ok {
			return nil, errors.New("bundle not installed")
		}
		if actor != "local" && previous.Actor != actor {
			return nil, errors.New("bundle belongs to another owner")
		}
		source, origin = previous.Source, previous.Registry
		in["inputs"] = previous.Inputs
	} else {
		p, ok := h.device.Packages[name]
		if !ok {
			return nil, errors.New("package not installed")
		}
		if actor != "local" && p.Owner != actor {
			return nil, errors.New("package belongs to another owner")
		}
		source, origin = p.Source, p.Registry
	}
	if str(in, "source") == "" {
		if origin != nil {
			if h.device.Registries[origin.Name] != origin.Endpoint || h.device.RegistryIDs[origin.Name] != origin.Instance || h.registryService(origin.Name) != origin.Service {
				return nil, errors.New("original Registry no longer available")
			}
			source = strings.Join([]string{origin.Name, origin.Kind, origin.Publisher, origin.Package}, "/")
		}
		in["source"] = source
	}
	plan, err := h.preview(ctx, actor, in, true)
	if err != nil {
		return nil, err
	}
	return h.commitPlan(ctx, actor, str(plan, "plan_id"), true)
}

// Installation is initialization, not reconciliation. Upgrades may refresh
// approved binaries, but cannot recreate deleted instances or reset settings.
func (h *Host) retainInstances(p *installPlan) error {
	if p.Bundle == "" {
		return nil
	}
	prior := h.device.Plans[h.device.BundlePlans[p.Bundle]]
	retained := []deviceInstance{}
	for _, old := range prior.Instances {
		i, found := h.device.Instances[old.Name]
		if !found {
			continue
		}
		if i.Owner != old.Owner || i.Package != old.Package || i.Bundle != p.Bundle {
			return errors.New("instance ownership changed")
		}
		next := slices.IndexFunc(p.Instances, func(next deviceInstance) bool { return next.Name == i.Name && next.Package == i.Package })
		if next < 0 {
			return fmt.Errorf("release instance %s before removing its definition", i.Name)
		}
		proposed := p.Instances[next]
		if hashValue(proposed.Service) != hashValue(i.Service) || (i.Delegation == nil) != (proposed.Delegation == nil) {
			return errors.New("upgrade would change Service or delegation")
		}
		if i.Delegation != nil {
			grant := *i.Delegation
			grant.SHA256 = proposed.Delegation.SHA256
			if hashValue(grant) != hashValue(proposed.Delegation) {
				return errors.New("delegated scope changed")
			}
			i.Delegation = &grant
		}
		retained = append(retained, i)
	}
	p.Instances = retained
	return nil
}

func (h *Host) canReplace(plan installPlan, old, next devicePackage) error {
	if plan.Actor != "local" && old.Owner != plan.Actor {
		return errors.New("package belongs to another owner")
	}
	for _, ref := range h.packageReferences(old.Name) {
		if plan.Bundle != "" && ref == "bundle:"+plan.Bundle {
			continue
		}
		x, ok := h.device.Instances[ref]
		if !ok || x.Bundle != plan.Bundle && !strings.HasPrefix(x.Owner, "manager:") {
			return fmt.Errorf("package is still used by %s", ref)
		}
		if strings.HasPrefix(x.Owner, "manager:") {
			if plan.Bundle == "" || !slices.ContainsFunc(plan.Instances, func(a deviceInstance) bool { return delegatedOwner(a) == x.Owner && !a.Desired }) {
				return fmt.Errorf("stop the owning manager before replacing %s", ref)
			}
		} else if x.Desired || plan.Actor != "local" && x.Owner != plan.Actor {
			return fmt.Errorf("stop or release %s before replacing package", ref)
		}
		if x.Service != nil && (next.Service == nil || x.Service.Name != next.Service.Name || slices.ContainsFunc(x.Service.Actions, func(a string) bool { return !slices.Contains(next.Service.Actions, a) })) {
			return errors.New("new package does not implement current Service")
		}
	}
	return nil
}
