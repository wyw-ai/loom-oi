package ois

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestSealDeviceBundle(t *testing.T) {
	type obj = map[string]any
	s := &Server{}
	host, raw, digest := "device", strings.Repeat("a", 64), strings.Repeat("b", 64)
	args := obj{"source": "bundle/lab/suite", "version": "1", "sha256": digest, "instance": obj{"name": "editor"}, "grant": true}
	reg := obj{"publisher": "lab", "kind": "bundle", "package": "suite", "entry_app": "editor"}
	exports := &protocol.AppExports{Name: protocol.DeviceInstanceRef(host, "editor"), Actions: []string{"open"}}
	instance := obj{"instance_id": "editor", "package": "editor", "exports": exports}
	preview := obj{"plan_id": raw, "host": host, "channel": host, "bundle": "suite", "sha256": digest, "version": "1",
		"packages": []obj{{"name": "editor", "registry": reg, "actions": []string{"open"}}}, "instances": []obj{instance}}
	seal := func() outcome {
		data, err := json.Marshal(preview)
		if err != nil {
			t.Fatal(err)
		}
		return s.sealDevicePlan(host, "owner", args, outcome{result: data})
	}
	out := seal()
	var reply obj
	if out.err != nil || json.Unmarshal(out.result, &reply) != nil {
		t.Fatal("expected approved preview", out.err)
	}
	key := reply["plan_id"].(string)
	if plan, scope := s.openDevicePlan(host, "owner", key); plan != raw || scope != deviceInstanceScope(host, "editor", "editor", "lab", exports) {
		t.Fatal("wrong entry scope")
	}
	if plan, _ := s.openDevicePlan(host, "other", key); plan != "" {
		t.Fatal("wrong enrollment")
	}
	for _, tc := range []struct {
		m     obj
		key   string
		value any
	}{
		{args, "source", "app/lab/editor"}, {args, "source", "bundle/lab/other"}, {args, "instance", obj{"name": "editor", "config": obj{}}},
		{args, "inputs", obj{}}, {reg, "publisher", "other"}, {reg, "entry_app", "other"}, {reg, "kind", "app"},
		{preview, "instances", []obj{instance, instance}}, {preview, "sha256", strings.Repeat("c", 64)},
	} {
		prior, existed := tc.m[tc.key]
		tc.m[tc.key] = tc.value
		if seal().err == nil {
			t.Errorf("accepted altered %s", tc.key)
		}
		if existed {
			tc.m[tc.key] = prior
		} else {
			delete(tc.m, tc.key)
		}
	}
}
