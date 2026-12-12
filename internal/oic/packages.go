package oic

import (
	"errors"
	"maps"

	"github.com/wyw-ai/loom-oi/apps/workspace"
)

// LegacyWorkspacePackage selects the v1 installation path only for a
// previously configured embedded manager and one of its workspace packages.
// Fresh deployments always install through the device lifecycle.
func LegacyWorkspacePackage(config, path string) bool {
	c, _, e := readConfig(config)
	if e != nil || c.WorkspaceManager == nil {
		return false
	}
	spec, e := readApp(path, c.AppConfig)
	return e == nil && spec.definition.Workspace != nil
}

// The authenticated local control listener is the only installation entry.
// Installing records the operator's unpacked package, without starting a worker
// or giving the management App access to the manifest path.
func (h *Host) Install(path string) (workspace.Package, error) {
	h.lifecycle.Lock()
	defer h.lifecycle.Unlock()
	var empty workspace.Package
	cfg := h.config.WorkspaceManager
	if cfg == nil {
		return empty, errors.New("workspace management is not enabled")
	}
	spec, err := readApp(path, h.config.AppConfig)
	if err != nil {
		return empty, err
	}
	code := spec.definition.App.Code
	if cfg.Packages[code] != "" {
		return empty, errors.New("package is managed by the OIC configuration")
	}
	if current := h.installed[code]; current != "" && current != spec.path {
		return empty, errors.New("another package has this code; uninstall it first")
	}
	runtime := workspaceRuntime{h: h, config: cfg}
	if _, err := runtime.checkPackage(code, spec); err != nil {
		return empty, err
	}
	if err := h.setPackage(code, spec.path); err != nil {
		return empty, err
	}
	return packageInfo(spec), nil
}

func packageInfo(spec *appSpec) workspace.Package {
	cfg := spec.definition.Workspace
	return workspace.Package{Code: spec.definition.App.Code, Version: cfg.Version, RootField: cfg.RootField, Actions: cfg.Actions}
}

func (h *Host) Packages() (any, error) {
	h.lifecycle.Lock()
	defer h.lifecycle.Unlock()
	cfg := h.config.WorkspaceManager
	if cfg == nil {
		return nil, errors.New("workspace management is not enabled")
	}
	runtime := workspaceRuntime{h: h, config: cfg}
	packages, failures := runtime.Packages()
	return map[string]any{"apps": packages, "errors": failures}, nil
}

func (h *Host) Uninstall(code string) error {
	h.lifecycle.Lock()
	defer h.lifecycle.Unlock()
	cfg := h.config.WorkspaceManager
	if cfg == nil {
		return errors.New("workspace management is not enabled")
	}
	if cfg.Packages[code] != "" {
		return errors.New("package is managed by the OIC configuration")
	}
	if h.installed[code] == "" {
		return errors.New("package is not installed")
	}
	if app := h.apps["workspace"]; app != nil && app.manager.UsesPackage(code) {
		return errors.New("package is still selected by a workspace")
	}
	return h.setPackage(code, "")
}

func (h *Host) setPackage(code, path string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return errors.New("OIC is stopping")
	}
	previous := h.installed
	h.installed = map[string]string{}
	maps.Copy(h.installed, previous)
	if path == "" {
		delete(h.installed, code)
	} else {
		h.installed[code] = path
	}
	if err := h.persistLocked(); err != nil {
		h.installed = previous
		return err
	}
	return nil
}
