package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

var maintenanceActions = []string{"list_expiring", "extend_retention", "revoke_read", "get_operation"}

type retentionPolicy struct {
	Purpose string `json:"purpose"`
	Seconds int64  `json:"ttl_seconds"`
	Maximum int64  `json:"max_seconds"`
}

type maintenanceGrant struct {
	InstanceRef       string   `json:"instance_ref"`
	Identity          string   `json:"identity"`
	SourceInstanceRef string   `json:"source_instance_ref"`
	SourceIdentity    string   `json:"source_identity"`
	Prefix            string   `json:"prefix"`
	Actions           []string `json:"actions"`
	Cleanup           bool     `json:"cleanup"`
}

func (c config) validatePolicy() error {
	p := c.Retention
	if p == nil {
		if c.Maintenance != nil {
			return errors.New("maintenance requires an explicit retention policy")
		}
		return nil
	}
	if strings.TrimSpace(p.Purpose) == "" || p.Seconds < 1 || p.Maximum < p.Seconds || p.Maximum > int64((1<<63-1)/time.Second) {
		return errors.New("retention requires purpose and positive ttl_seconds <= max_seconds")
	}
	if g := c.Maintenance; g != nil {
		if c.Root != "" || strings.TrimSpace(g.InstanceRef) == "" || strings.TrimSpace(g.Identity) == "" ||
			strings.TrimSpace(g.SourceInstanceRef) == "" || strings.TrimSpace(g.SourceIdentity) == "" ||
			!validPath(g.Prefix, true) || len(g.Actions) == 0 || g.InstanceRef == g.SourceInstanceRef || g.Identity == g.SourceIdentity {
			return errors.New("maintenance needs a separate instance, caller, source scope, prefix and actions; it cannot have a local root")
		}
		for _, action := range g.Actions {
			if !slices.Contains(maintenanceActions, action) {
				return errors.New("unknown maintenance permission")
			}
		}
	}
	return nil
}

type retained struct {
	Ref       fileRef    `json:"file_ref"`
	Until     time.Time  `json:"readable_until"`
	Maximum   time.Time  `json:"maximum_until"`
	Rev       int64      `json:"retention_revision"`
	Revoked   *time.Time `json:"revoked_at,omitempty"`
	CleanupID string     `json:"cleanup_request_id,omitempty"`
	Cleared   bool       `json:"original_cleared"`
}

func (r *retained) active(now time.Time) bool {
	return r != nil && r.Revoked == nil && r.CleanupID == "" && !r.Cleared && now.Before(r.Until)
}

type scope struct {
	Provider          string `json:"provider"`
	SourceInstanceRef string `json:"source_instance_ref"`
	Identity          string `json:"source_identity"`
	Purpose           string `json:"purpose"`
	Prefix            string `json:"prefix"`
}
type operation struct {
	Scope    scope     `json:"scope"`
	Request  string    `json:"request_id"`
	Action   string    `json:"operation"`
	Ref      fileRef   `json:"file_ref"`
	Expected int64     `json:"expected_revision"`
	Revision int64     `json:"retention_revision"`
	Until    time.Time `json:"readable_until"`
	At       time.Time `json:"processed_at"`
	Result   string    `json:"result"`
	Pending  []string  `json:"pending"`
	Proof    string    `json:"receipt"`
}

// One authority per logical namespace. Keep it outside the object tree so
// restoring the object tree alone cannot rewind withdrawals or tombstones.
type ledger struct {
	Scope      string               `json:"namespace"`
	Policy     retentionPolicy      `json:"policy"`
	Items      map[string]*retained `json:"items"`
	Operations map[string]operation `json:"operations"`
	Approval   string               `json:"migration_approval,omitempty"`
}

const ledgerLimit = 16 << 20

func ledgerKey(ns string) string { return "oi-retention-v1/" + path.Base(ns) + ".json" }

func (s *service) ledger(ctx context.Context, ns string) (*ledger, error) {
	book, err := s.loadLedger(ctx, ns)
	if err != nil || book != nil || s.policy == nil {
		return book, err
	}
	// A configured namespace can be initialized automatically only when
	// no metadata or prior binding exists. Never hide existing receipts
	// merely because a user uploaded another file after changing config.
	if err := s.walkMetadata(ctx, ns, ".", func(string) error {
		return fail("MIGRATION_REQUIRED", "approve the existing file references before enabling retention")
	}); err != nil {
		return nil, err
	}
	return s.newLedger(ns), nil
}

func (s *service) newLedger(ns string) *ledger {
	return &ledger{Scope: ns, Policy: *s.policy, Items: map[string]*retained{}, Operations: map[string]operation{}}
}

func (s *service) newItem(ref fileRef, now time.Time) *retained {
	return &retained{Ref: ref, Rev: 1, Until: now.Add(time.Duration(s.policy.Seconds) * time.Second), Maximum: now.Add(time.Duration(s.policy.Maximum) * time.Second)}
}

func (s *service) loadLedger(ctx context.Context, ns string) (*ledger, error) {
	data, err := s.dav.read(ctx, ledgerKey(ns), ledgerLimit)
	if errors.Is(err, httpFailure(404)) {
		// A restored object tree without its authoritative ledger is
		// quarantined. Never initialize a replacement ledger on a write.
		_, markerErr := s.dav.properties(ctx, path.Join(ns, ".oi-retention-bound"), 0)
		if !errors.Is(markerErr, httpFailure(404)) {
			return nil, fail("RETENTION_UNAVAILABLE", "reconcile the authoritative ledger before reopening the store")
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if s.policy == nil {
		return nil, fail("RETENTION_UNAVAILABLE", "a bound namespace cannot be opened without its retention policy")
	}
	var book ledger
	if !json.Valid(data) || decode(data, &book) != nil || book.Scope != ns || book.Policy != *s.policy || book.Items == nil || book.Operations == nil {
		return nil, fail("RETENTION_UNAVAILABLE", "retention scope unavailable")
	}
	for k, r := range book.Items {
		if !validPath(k, false) || r == nil || r.Ref.Store != s.store || r.Ref.ID != ns+"/"+k || r.Rev < 1 || r.Until.IsZero() || r.Until.After(r.Maximum) {
			return nil, fail("RETENTION_UNAVAILABLE", "invalid retention record")
		}
	}
	return &book, nil
}

// Caller holds the common commit lock. A partially written ledger must
// never replace the last confirmed revision. Recheck after lost responses.
func (s *service) save(ctx context.Context, book *ledger) error {
	key := ledgerKey(book.Scope)
	data, err := json.Marshal(book)
	if err != nil || len(data) > ledgerLimit {
		return fail("CAPACITY_EXCEEDED", "retention ledger at capacity")
	}
	if err = s.dav.mkdirAll(ctx, path.Dir(key)); err != nil {
		return err
	}
	stage := path.Join(path.Dir(key), ".oi-stage-"+unique())
	defer func() {
		c, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.dav.command(c, "DELETE", stage, nil, 0, nil)
	}()
	verify := func(name string) func(context.Context) error {
		return func(c context.Context) error {
			got, e := s.dav.read(c, name, ledgerLimit)
			if e != nil {
				return e
			}
			if !bytes.Equal(got, data) {
				return errors.New("unconfirmed retention revision")
			}
			return nil
		}
	}
	if err = s.dav.putBytes(ctx, stage, data); err != nil && !errors.Is(err, httpFailure(202)) {
		return err
	}
	if err = s.await(ctx, verify(stage)); err != nil {
		return err
	}
	_ = s.dav.command(ctx, "MOVE", stage, nil, 0, map[string]string{"Destination": s.dav.address(key), "Overwrite": "T"})
	if err = s.await(context.WithoutCancel(ctx), verify(key)); err != nil {
		return fail("COMMIT_UNCONFIRMED", "verify the retention operation before retrying")
	}
	return nil
}

func (s *service) register(ctx context.Context, ns string, entry receipt, metaExists bool) error {
	book, err := s.ledger(ctx, ns)
	if err != nil {
		return err
	}
	if book == nil {
		return nil
	}
	if r := book.Items[entry.Path]; r != nil {
		if r.Ref != entry.Ref || !r.active(s.clock()) {
			return fail("ALREADY_EXISTS", "immutable path already reserved")
		}
	} else if metaExists {
		return fail("RETENTION_UNAVAILABLE", "existing object has no retention grant")
	} else {
		book.Items[entry.Path] = s.newItem(entry.Ref, s.clock().UTC())
		if err = s.save(ctx, book); err != nil {
			return err
		}
	}
	return s.bind(ctx, ns)
}

func (s *service) bind(ctx context.Context, ns string) error {
	marker := path.Join(ns, ".oi-retention-bound")
	_, err := s.dav.properties(ctx, marker, 0)
	if errors.Is(err, httpFailure(404)) {
		if err = s.dav.putBytes(ctx, marker, []byte("{}")); err != nil && !errors.Is(err, httpFailure(202)) {
			return err
		}
		err = s.await(ctx, func(check context.Context) error {
			_, e := s.dav.properties(check, marker, 0)
			return e
		})
	}
	return err
}

func (s *service) readable(book *ledger, entry receipt) (receipt, error) {
	if book == nil {
		return entry, nil
	}
	r := book.Items[entry.Path]
	if !r.active(s.clock()) || r.Ref != entry.Ref {
		return receipt{}, fail("NOT_FOUND", "object unavailable")
	}
	entry.Rev = r.Rev
	entry.Until = r.Until.Format(time.RFC3339Nano)
	return entry, nil
}

func (s *service) source() string {
	return namespace(s.store, s.grant.SourceInstanceRef, s.grant.SourceIdentity)
}

func (s *service) scope() scope {
	g := s.grant
	return scope{s.store, g.SourceInstanceRef, g.SourceIdentity, s.policy.Purpose, g.Prefix}
}

func (s *service) allowed(key string) bool {
	return validPath(key, false) && (s.grant.Prefix == "." || strings.HasPrefix(key, s.grant.Prefix+"/"))
}

func fingerprint(data any) string {
	raw, _ := json.Marshal(data)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

type expiring struct {
	retained
	Scope    scope  `json:"scope"`
	Readable bool   `json:"readable"`
	Extend   bool   `json:"can_extend"`
	State    string `json:"cleanup_state"`
}

func (s *service) expiring(book *ledger, input json.RawMessage) (any, error) {
	var a struct {
		Before time.Time `json:"before"`
		Limit  *int      `json:"limit"`
		Cursor string    `json:"cursor"`
	}
	if err := decode(input, &a); err != nil {
		return nil, err
	}
	limit := 100
	if a.Limit != nil {
		limit = *a.Limit
	}
	if a.Before.IsZero() || limit < 1 || limit > 200 {
		return nil, fail("INVALID_ARGUMENT", "before and limit in 1..200 required")
	}
	now := s.clock()
	rows := []expiring{}
	for k, r := range book.Items {
		if !s.allowed(k) || !r.Until.Before(a.Before) {
			continue
		}
		state := "scheduled"
		if r.Cleared {
			state = "original_cleared"
		} else if !r.Until.After(now) {
			state = "pending"
		}
		rows = append(rows, expiring{*r, s.scope(), r.active(now), r.active(now) && r.Until.Before(r.Maximum) && slices.Contains(s.grant.Actions, "extend_retention"), state})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Until.Equal(rows[j].Until) {
			return rows[i].Ref.ID < rows[j].Ref.ID
		}
		return rows[i].Until.Before(rows[j].Until)
	})
	stamp := fingerprint([]any{s.grant, a.Before, rows})
	start := 0
	if a.Cursor != "" {
		tag, n, ok := strings.Cut(a.Cursor, ":")
		pos, err := strconv.Atoi(n)
		if !ok || tag != stamp || err != nil || pos < 0 || pos >= len(rows) {
			return nil, fail("STALE_CURSOR", "recheck the current retention records")
		}
		start = pos
	}
	end, size := start, 0
	for end < len(rows) && end-start < limit {
		raw, _ := json.Marshal(rows[end])
		if size+len(raw) > 700<<10 && end > start {
			break
		}
		size += len(raw)
		end++
	}
	var next any
	if end < len(rows) {
		next = stamp + ":" + strconv.Itoa(end)
	}
	return map[string]any{"entries": rows[start:end], "next_cursor": next}, nil
}

type change struct {
	Request  string  `json:"request_id"`
	Ref      fileRef `json:"file_ref"`
	Revision int64   `json:"expected_revision"`
}

func (s *service) maintain(ctx context.Context, caller, action string, input json.RawMessage) (any, error) {
	g := s.grant
	if caller != namespace(s.store, g.InstanceRef, g.Identity) || !slices.Contains(g.Actions, action) {
		return nil, fail("ACCESS_DENIED", "maintenance grant required")
	}
	ns := s.source()
	if action == "list_expiring" {
		book, err := s.ledger(ctx, ns)
		if err != nil {
			return nil, err
		}
		return s.expiring(book, input)
	}
	var a change
	var until time.Time
	switch action {
	case "extend_retention":
		var arg struct {
			change
			Until time.Time `json:"until"`
		}
		if err := decode(input, &arg); err != nil {
			return nil, err
		}
		if arg.Until.IsZero() {
			return nil, fail("INVALID_ARGUMENT", "until required")
		}
		a, until = arg.change, arg.Until.UTC()
	case "revoke_read":
		if err := decode(input, &a); err != nil {
			return nil, err
		}
	case "get_operation":
		var arg struct {
			Request string `json:"request_id"`
		}
		if err := decode(input, &arg); err != nil {
			return nil, err
		}
		a.Request = arg.Request
	}
	if strings.TrimSpace(a.Request) == "" || len(a.Request) > 128 {
		return nil, fail("INVALID_ARGUMENT", "request_id required")
	}
	oid := caller + "/" + a.Request
	if strings.HasPrefix(a.Request, "cleanup-") {
		if action != "get_operation" {
			return nil, fail("INVALID_ARGUMENT", "cleanup request IDs are reserved")
		}
		oid = a.Request
	}
	if action != "get_operation" {
		unlock, err := s.dav.commitLock(ctx, path.Join(ns, "commit.lock"))
		if err != nil {
			return nil, err
		}
		defer unlock()
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 35*time.Second)
		defer cancel()
	}
	book, err := s.ledger(ctx, ns)
	if err != nil {
		return nil, err
	}
	proof := fingerprint([]any{caller, action, a, until, s.scope()})
	if old, ok := book.Operations[oid]; ok {
		key, match := strings.CutPrefix(old.Ref.ID, ns+"/")
		if !match || !s.allowed(key) {
			return nil, fail("ACCESS_DENIED", "operation outside grant")
		}
		if action != "get_operation" && old.Proof != proof {
			return nil, fail("CONFLICT", "request_id already used with other parameters")
		}
		return old, nil
	}
	if action == "get_operation" {
		return nil, fail("NOT_FOUND", "no such operation")
	}
	key, ok := strings.CutPrefix(a.Ref.ID, ns+"/")
	item := book.Items[key]
	if !ok || !s.allowed(key) || item == nil || item.Ref != a.Ref {
		return nil, fail("ACCESS_DENIED", "reference outside grant")
	}
	if item.Rev != a.Revision {
		return nil, fail("STALE_REVISION", "recheck retention revision")
	}
	now := s.clock().UTC()
	if !item.active(now) {
		return nil, fail("NOT_READABLE", "object expired or withdrawn")
	}
	op := operation{Scope: s.scope(), Request: a.Request, Action: action, Ref: a.Ref, Expected: a.Revision, Revision: a.Revision + 1, At: now, Proof: proof, Pending: []string{}}
	if action == "extend_retention" {
		if !until.After(item.Until) || until.After(item.Maximum) {
			return nil, fail("RETENTION_DENIED", "requested deadline outside the approved window")
		}
		item.Until = until
		op.Result = "extended"
	} else {
		item.Revoked = &now
		op.Result = "revoked"
		op.Pending = []string{"original", "backups", "independent_copies"}
	}
	item.Rev++
	op.Until = item.Until
	book.Operations[oid] = op
	if err = s.save(ctx, book); err != nil {
		return nil, err
	}
	return op, nil
}
