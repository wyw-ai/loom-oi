package ois

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/wyw-ai/loom-core/storage"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// Only an authenticated program parent may nominate local bindings. Never
// forward the binding table or its principal to the device running the code.
type localBinding struct {
	Service  string `json:"service"`
	Action   string `json:"action"`
	Source   Source `json:"expected_source"`
	Revision string `json:"expected_revision,omitempty"`
}

type localReceipt struct {
	Child     string          `json:"child_id"`
	Name      string          `json:"action"`
	Arguments map[string]any  `json:"arguments"`
	Call      string          `json:"call_id"`
	Status    string          `json:"status"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *protocol.Error `json:"error,omitempty"`
	Omitted   bool            `json:"result_omitted,omitempty"`
}
type localAttempt struct {
	fingerprint string
	receipt     localReceipt
	done        chan struct{}
}
type localDirectoryKey struct{}
type localMemberKey struct{}
type localDirectory struct {
	tools    map[string]bool
	bindings map[string]localBinding
	mu       sync.Mutex
	closed   bool
	calls    map[string]*localAttempt
	order    []string
	bytes    int
}

// A delegated request cannot invoke another executor, a device manager,
// a workspace alias or a reverse SDK entry. Recheck on the dispatch replica.
func (s *Server) localMemberLocked(id string, src Source) bool {
	ch := s.state.Channels[src.Channel]
	p := s.state.Published[id]
	// A bare files/shell/skills provider can declare its capability before
	// any project exists. Only actual bindings or managers need mediation.
	role := s.sourceAppLocked(src).Workspace
	if src.App == "oic" || s.sdkPeerLocked(src.Channel) != "" || p.Management || p.Aggregate ||
		slices.Contains(ch.ManagedApps, src.App) || slices.Contains(ch.DelegateActions, src.App+"."+src.Action) ||
		s.isManagerLocked(id) || s.state.WorkspaceHosts[id] != "" || s.state.WorkspaceSources[instanceKey(src)] != "" ||
		(role != nil && (role.Role == "manager" || role.Role == "member" || role.WorkspaceID != "")) {
		return false
	}
	for service, publication := range s.state.Published {
		if !publication.Aggregate {
			continue
		}
		for _, member := range s.state.Services[service].Actions {
			if member.Source == src {
				return false
			}
		}
	}
	return true
}

func (d *localDirectory) invoke(ctx context.Context, s *Server, parent *nativeParent, bearer string, b localBinding, f protocol.Frame) outcome {
	deny := func(msg string) outcome { return outcome{err: protocol.Err("FORBIDDEN", msg)} }
	sig, _ := json.Marshal([]any{f.Action, f.Input})
	hash := storage.Digest(string(sig))
	d.mu.Lock()
	if d.closed || parent.ctx.Err() != nil || !time.Now().Before(parent.deadline) {
		d.mu.Unlock()
		return deny("program already settled")
	}
	if prior := d.calls[f.ChildID]; prior != nil {
		d.mu.Unlock()
		if prior.fingerprint != hash {
			return outcome{err: protocol.Err("REQUEST_CONFLICT", "child ID reused with different arguments")}
		}
		select {
		case <-ctx.Done():
			return outcome{err: protocol.Err("CALL_RESULT_UNKNOWN", "duplicate awaiting result")}
		case <-prior.done:
			return outcome{result: prior.receipt.Result}
		}
	}
	if len(d.calls) >= 128 || d.bytes+len(sig) > 512<<10 {
		d.mu.Unlock()
		return outcome{err: protocol.Err("CAPACITY_EXCEEDED", "delegated invocation audit limit")}
	}
	a := &localAttempt{fingerprint: hash, done: make(chan struct{}), receipt: localReceipt{Child: f.ChildID, Name: f.Action, Arguments: f.Input, Status: "unknown"}}
	d.calls[f.ChildID] = a
	d.order = append(d.order, f.ChildID)
	d.bytes += len(sig)
	d.mu.Unlock()

	ctx, stop := context.WithDeadline(ctx, parent.deadline)
	defer stop()
	ctx = context.WithValue(ctx, localMemberKey{}, true)
	stable := storage.Digest(parent.peer, parent.request, f.ChildID)
	id, res := s.invoke(ctx, b.Service, b.Action, f.Input, bearer, true, "", &b.Source, nil, stable, b.Revision)
	data, _ := json.Marshal(res.mcpBody(id))
	status := "succeeded"
	if res.err != nil {
		status = "failed"
		if id == "" {
			status = "rejected"
		}
		switch res.err.Code {
		case "CALL_RESULT_UNKNOWN":
			status = "unknown"
		case "CANCELLED":
			status = "cancelled"
		}
	}
	d.mu.Lock()
	a.receipt.Call, a.receipt.Status, a.receipt.Result, a.receipt.Error = id, status, data, res.err
	close(a.done)
	d.mu.Unlock()
	return outcome{result: data}
}

func (d *localDirectory) finish() []localReceipt {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closed = true
	records := make([]localReceipt, 0, len(d.order))
	for _, id := range d.order {
		r := d.calls[id].receipt
		d.bytes += len(r.Result)
		if d.bytes > 768<<10 {
			r.Result = nil
			r.Omitted = true
		}
		records = append(records, r)
	}
	return records
}
