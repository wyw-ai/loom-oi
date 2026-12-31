package oic

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
)

// The durable policy belongs to the logical instance, never to a transient
// worker. Durations are expressed in seconds on the CLI and in device.json.
type replicaPolicy struct {
	Replicas        int    `json:"replicas"`
	MaxUnavailable  int    `json:"max_unavailable"`
	MaxSurge        int    `json:"max_surge"`
	MinReadySeconds int    `json:"min_ready_seconds"`
	DrainTimeout    int    `json:"drain_timeout"`
	HTTPPort        int    `json:"http_port,omitempty"`
	RestartID       string `json:"restart_id,omitempty"`
}

func (p replicaPolicy) validate() error {
	if p.Replicas < 1 || p.MaxUnavailable < 0 || p.MaxUnavailable >= p.Replicas || p.MaxSurge < 0 ||
		(p.MaxSurge == 0 && p.MaxUnavailable == 0) || p.MinReadySeconds < 0 || p.MinReadySeconds > 86400 ||
		p.DrainTimeout < 1 || p.DrainTimeout > 86400 || p.HTTPPort < 0 || p.HTTPPort > 65535 || len(p.RestartID) > 256 {
		return errors.New("invalid replica counts, rollout budget, readiness/drain seconds or loopback port")
	}
	return nil
}

// Local administrator only. Do not silently change another instance using
// this package, a delegated installation, or a remotely approved Action set.
func (h *Host) rolloutInstance(ctx context.Context, in map[string]any) (any, error) {
	id, source := str(in, "instance_id"), str(in, "source")
	i := h.device.Instances[id]
	old := h.device.Packages[i.Package]
	if id == "" || i.Name != id || i.Owner != "local" || i.Bundle != "" || i.DevicePublisher != "" ||
		i.Delegation != nil || h.config.Management.InstanceManagers[id].Package != "" ||
		old.Owner != "local" || old.Registry != nil || !slices.Equal(h.packageReferences(i.Package), []string{id}) {
		return nil, errors.New("rollout requires an independent local instance with an exclusive local package")
	}
	if expected := str(in, "expected_revision"); expected != "" && expected != i.Revision {
		return nil, errors.New("instance revision changed, review a fresh rollout plan")
	}
	if !filepath.IsAbs(source) || filepath.Base(source) != "app.yaml" {
		return nil, errors.New("expected absolute path to app.yaml")
	}
	var policy replicaPolicy
	if err := parseObject(in["policy"], &policy); err != nil {
		return nil, err
	}
	if err := policy.validate(); err != nil {
		return nil, err
	}
	// Replaying an operation or changing only capacity preserves live workers.
	if policy.RestartID == "" && i.Rollout != nil {
		policy.RestartID = i.Rollout.RestartID
	}
	dry, _ := in["dry_run"].(bool)
	digest := str(in, "sha256")
	if !dry && !validDigest(digest) {
		return nil, errors.New("review the rollout with --dry-run and provide the approved sha256")
	}
	plan, err := h.preparePlan(ctx, "local", map[string]any{"source": source, "name": i.Package, "sha256": digest}, true)
	if err != nil {
		return nil, err
	}
	if plan.Bundle != "" || len(plan.Packages) != 1 || (!dry && plan.SHA256 != digest) {
		return nil, errors.New("rollout artifact does not match approval")
	}
	if err = h.checkPlan(*plan, map[string]bool{}); err != nil {
		return nil, err
	}
	pkg := plan.Packages[0]
	if err = h.verifyPackage(ctx, pkg); err != nil {
		return nil, err
	}
	spec, err := readInstalled(h.packagePath(pkg), h.config.AppConfig)
	if err != nil {
		return nil, err
	}
	spec.definition.Exports = i.Exports
	if spec.definition.Workspace != nil {
		return nil, errors.New("workspace packages do not support a local replica pool")
	}
	settings, _, _ := h.instanceSettings(i)
	if h.instancePrivateDir(i, spec, settings) != "" {
		return nil, errors.New("configure shared state explicitly before enabling replicas")
	}
	h.mu.RLock()
	a := h.apps[id]
	unsafe := a != nil && (a.manager != nil || a.workspace != nil || len(a.dynamic) > 0 || len(a.publications) > 0)
	h.mu.RUnlock()
	if unsafe {
		return nil, errors.New("dynamic actions and workspace managers cannot use a replica pool")
	}
	if a != nil {
		if (i.Rollout == nil && policy.HTTPPort != 0) || (i.Rollout != nil && policy.HTTPPort != i.Rollout.HTTPPort) {
			return nil, errors.New("stop the existing instance before transferring its HTTP listener")
		}
		if hashValue(a.spec.definition.Actions) != hashValue(spec.definition.Actions) || hashValue(a.spec.definition.Events) != hashValue(spec.definition.Events) {
			return nil, errors.New("incompatible action or event contract: cannot mix generations")
		}
		if err = h.verifyPackage(ctx, old); err != nil {
			return nil, err
		}
	}
	result := pkg.info()
	result["instance_id"], result["package"], result["replicas"], result["dry_run"] = id, i.Package, policy.Replicas, dry
	result["rollout"] = policy
	next := i
	next.Rollout = &policy
	next.Desired = true
	if i.Rollout == nil || *i.Rollout != policy || !i.Desired || old.Tree != pkg.Tree || old.Source != pkg.Source {
		next.Revision = hashValue([]any{next, pkg.Tree, pkg.Source})
	}
	result["previous_revision"], result["revision"] = i.Revision, next.Revision
	result["host"], result["channel"] = h.config.Host.ID, h.Config().Channel.ID
	// checkPlan has already validated that the new manifest still implements
	// every previously approved export. Additional exports stay ungranted.
	result["instance_exports"], result["exports_compatible"] = i.Exports, true
	if dry {
		return result, nil
	}
	commit := func() error {
		return h.change(func(d *deviceState) {
			d.dropReceipts(pkg.Name, "")
			d.Packages[pkg.Name] = pkg
			d.Instances[id] = next
		})
	}
	if a == nil {
		_, err = h.activatePool(ctx, next, spec, settings, pkg.Tree, commit)
	} else {
		err = h.rollPool(ctx, a, i, next, spec, settings, old.Tree, pkg.Tree, commit)
	}
	if err != nil {
		return nil, err
	}
	result["installed"], result["ready_replicas"] = true, h.instanceView(next)["ready_replicas"]
	return result, nil
}

func (h *Host) activatePool(ctx context.Context, i deviceInstance, spec *appSpec, settings map[string]any, tree string, commit func() error) (any, error) {
	if err := i.Rollout.validate(); err != nil {
		return nil, err
	}
	a := &loadedApp{spec: spec, instanceID: i.Name, pool: newPool(h.ctx)}
	active := false
	defer func() {
		if !active {
			a.indexMembers()
			_ = stopApp(a)
		}
	}()
	for len(a.pool.members) < i.Rollout.Replicas {
		m, err := h.launchReplica(ctx, i, spec, settings, tree)
		if err != nil {
			return nil, err
		}
		a.pool.members = append(a.pool.members, m)
	}
	a.indexMembers()
	for _, m := range a.pool.members {
		if !m.checkHTTP(ctx) {
			return nil, errors.New("initial replica lost readiness before publication")
		}
	}
	h.mu.Lock()
	if h.closed || ctx.Err() != nil || h.apps[i.Name] != nil || a.pool.ready() != i.Rollout.Replicas {
		h.mu.Unlock()
		return nil, errors.New("cannot activate pending replica pool")
	}
	h.apps[i.Name] = a
	ack := h.markChangedLocked(a)
	err := h.checkRegistrationLocked()
	if err == nil {
		err = a.pool.bind(h, i.Rollout.HTTPPort)
	}
	if err == nil && commit != nil {
		err = commit()
	}
	if err != nil {
		delete(h.apps, i.Name)
		h.mu.Unlock()
		return nil, err
	}
	active = true
	h.mu.Unlock()
	for _, m := range a.pool.members {
		h.monitorHTTP(a, m)
	}
	h.requestPublication(ctx, i.Name, "", ack)
	go h.watchPool(a)
	return h.instanceView(i), nil
}

// Preserve the same loadedApp and call records throughout a live change. A
// legacy singleton stays in service until all required candidates are ready.
func (h *Host) rollPool(ctx context.Context, a *loadedApp, i, next deviceInstance, spec *appSpec, settings map[string]any, previous, tree string, commit func() error) error {
	singleton := a.pool == nil
	if singleton {
		h.mu.Lock()
		if len(a.publications) > 0 || len(a.dynamic) > 0 {
			h.mu.Unlock()
			return errors.New("instance gained dynamic actions")
		}
		a.pool = newPool(h.ctx)
		m := &replicaMember{group: &loadedApp{spec: a.spec, workers: a.workers}, tree: "singleton"}
		m.streamCtx, m.stopStreams = context.WithCancel(h.ctx)
		a.pool.members = []*replicaMember{m}
		a.indexMembers()
		h.mu.Unlock()
		i.Rollout = &replicaPolicy{Replicas: 1, MaxSurge: 1, DrainTimeout: next.Rollout.DrainTimeout}
	}
	err := h.converge(ctx, a, next, spec, settings, tree)
	if err == nil {
		h.mu.Lock()
		if ctx.Err() != nil || a.pool.ready() != next.Rollout.Replicas {
			err = errors.New("rollout lost readiness before commit")
		} else {
			// During convergence the registration still contains the previous
			// package's docs. Check the final snapshot before making it durable.
			old := a.spec
			a.spec = spec
			if err = h.checkRegistrationLocked(); err == nil {
				err = commit()
			}
			if err != nil {
				a.spec = old
			}
		}
		h.mu.Unlock()
	}
	if err != nil {
		if singleton && len(a.pool.members) > 0 && a.pool.members[0].tree == "singleton" {
			previous = "singleton"
		}
		if rollback := h.converge(h.ctx, a, i, a.spec, settings, previous); rollback != nil {
			err = errors.Join(err, fmt.Errorf("could not restore original workers: %w", rollback))
		}
		if singleton && len(a.pool.members) == 1 && a.pool.members[0].tree == previous {
			h.mu.Lock()
			a.workers = a.pool.members[0].group.workers
			a.pool.close()
			a.pool = nil
			h.mu.Unlock()
		}
		return err
	}
	if singleton {
		go h.watchPool(a)
	}
	h.publishRegistration()
	return nil
}

// One change at a time consumes at most one surge slot. Never pay for a
// scale-down by draining the last healthy member or replaying a failed write.
func (h *Host) converge(ctx context.Context, a *loadedApp, i deviceInstance, spec *appSpec, settings map[string]any, tree string) error {
	policy := i.Rollout
	desired := policy.Replicas
	failureBudget := max(desired, len(a.pool.members))
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := h.ctx.Err(); err != nil {
			return err
		}
		var old, dead *replicaMember
		members := a.pool.members
		for _, m := range members {
			if !m.alive() {
				dead = m
				break
			}
			if old == nil && (m.tree != tree || m.restartID != policy.RestartID) {
				old = m
			}
		}
		if dead != nil {
			failureBudget--
			if failureBudget < 0 {
				return errors.New("repeated replica failures during rollout")
			}
			if err := h.removeReplica(ctx, a, dead, 0, policy.DrainTimeout); err != nil {
				return err
			}
			continue
		}
		n := len(members)
		if n == desired && old == nil {
			return nil
		}
		if n < desired || (n == desired && policy.MaxSurge > 0) {
			m, err := h.launchReplica(ctx, i, spec, settings, tree)
			if err != nil {
				return err
			}
			if err = h.addReplica(a, m); err != nil {
				return err
			}
			continue
		}
		// Free the slot of a degraded worker before reducing healthy capacity,
		// even when rolling back a partially-applied generation.
		h.mu.RLock()
		for _, member := range members {
			if !member.ready() {
				old = member
				if member.tree != tree || member.restartID != policy.RestartID {
					break
				}
			}
		}
		if old != nil && !old.ready() && old.tree == tree && old.restartID == policy.RestartID {
			failureBudget--
		}
		h.mu.RUnlock()
		if failureBudget < 0 {
			return errors.New("new generation repeatedly lost readiness during rollout")
		}
		if old == nil {
			old = members[n-1]
		}
		if err := h.removeReplica(ctx, a, old, desired-policy.MaxUnavailable, policy.DrainTimeout); err != nil {
			return err
		}
	}
}
