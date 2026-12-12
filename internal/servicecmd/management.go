package servicecmd

import (
	"encoding/json"
	"path/filepath"
)

type managementRequest struct {
	Action string         `json:"action"`
	Input  map[string]any `json:"input"`
}

// ManageOIC is intentionally limited to OIC's authenticated local control
// listener. The network-facing App never receives this credential.
func ManageOIC(config, action string, input map[string]any) (map[string]any, error) {
	path, e := filepath.Abs(config)
	if e != nil {
		return nil, e
	}
	dir, e := stateDir("oic", path)
	if e != nil {
		return nil, e
	}
	c, e := readControl(dir, path)
	if e != nil {
		return nil, e
	}
	b, e := request(c, "/manage", managementRequest{action, input})
	if e != nil {
		return nil, e
	}
	var obj map[string]any
	e = json.Unmarshal(b, &obj)
	return obj, e
}
