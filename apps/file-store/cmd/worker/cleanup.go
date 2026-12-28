package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"regexp"
	"strings"
	"time"
)

// Only the separately configured provider worker runs this loop. Each
// attempt is bounded by the common commit lock. Retry with the same request
// ID after a restart or when the provider cannot confirm the deletion.
func (s *service) sweepLoop(parent context.Context) {
	for parent.Err() == nil {
		ctx, cancel := context.WithTimeout(parent, 35*time.Second)
		more, err := s.sweep(ctx)
		cancel()
		if err != nil && parent.Err() == nil {
			fmt.Fprintln(os.Stderr, "file-store cleanup pending:", classify(err).Code)
		}
		delay := 30 * time.Second
		if more && err == nil {
			delay = 100 * time.Millisecond
		}
		select {
		case <-parent.Done():
			return
		case <-time.After(delay):
		}
	}
}

func (s *service) sweep(ctx context.Context) (bool, error) {
	if s.grant == nil || !s.grant.Cleanup {
		return false, fail("ACCESS_DENIED", "provider cleanup grant required")
	}
	ns := s.source()
	if _, err := s.dav.properties(ctx, ns, 0); errors.Is(err, httpFailure(404)) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	unlock, err := s.dav.commitLock(ctx, path.Join(ns, "commit.lock"))
	if err != nil {
		return false, err
	}
	defer unlock()
	book, err := s.ledger(ctx, ns)
	if err != nil {
		return false, err
	}
	now := s.clock().UTC()
	// Rotate failed items behind any never-attempted items.
	var key string
	var last time.Time
	for k, r := range book.Items {
		if !s.allowed(k) || r.Cleared || now.Before(r.Until) {
			continue
		}
		op := book.Operations[r.CleanupID]
		if key == "" || op.At.Before(last) {
			key, last = k, op.At
		}
	}
	if key == "" {
		return false, nil
	}
	marker, err := s.dav.read(ctx, path.Join(ns, ".oi-retention-bound"), 32)
	if err != nil || string(marker) != "{}" {
		return false, fail("CLEANUP_UNSAFE", "missing or invalid namespace binding")
	}
	r := book.Items[key]
	if r.CleanupID == "" {
		r.CleanupID = "cleanup-" + unique()
		book.Operations[r.CleanupID] = operation{Scope: s.scope(), Request: r.CleanupID, Action: "cleanup", Ref: r.Ref, Expected: r.Rev, Revision: r.Rev,
			Until: r.Until, Result: "pending", Pending: []string{"original", "backups", "independent_copies"}}
	}
	op := book.Operations[r.CleanupID]
	if !strings.HasPrefix(r.CleanupID, "cleanup-") || op.Scope != s.scope() || op.Ref != r.Ref ||
		op.Revision != r.Rev || op.Expected != r.Rev || op.Request != r.CleanupID ||
		op.Action != "cleanup" || op.Result != "pending" || !r.Until.Equal(op.Until) {
		return false, fail("STALE_REVISION", "cleanup receipt does not match the current revision")
	}
	op.At = now
	op.Proof = fingerprint([]any{op.Request, r.Ref, r.Rev, op.Result, now})
	book.Operations[op.Request] = op
	if err = s.save(ctx, book); err != nil {
		return false, err
	}
	// Check the concrete object and its immutable commit metadata. No API
	// accepts a user-supplied deletion path or recursive directory deletion.
	target := path.Join(ns, "files", key)
	_, err = s.dav.properties(ctx, target, 0)
	if err == nil {
		current, e := s.metadata(ctx, ns, key)
		if e != nil {
			return false, e
		}
		if current.Ref != r.Ref {
			return false, fail("INVALID_METADATA", "object differs from cleanup request")
		}
		etag, e := s.verifyObject(ctx, target, r.Ref)
		if e != nil {
			return false, e
		}
		if !strongETag.MatchString(etag) {
			return false, fail("CLEANUP_UNSAFE", "a strong entity tag is required for cleanup")
		}
		if e = s.checkConditionalDelete(ctx, path.Dir(target)); e != nil {
			return false, e
		}
		e = s.dav.command(ctx, "DELETE", target, nil, 0, map[string]string{"If-Match": etag})
		if errors.Is(e, httpFailure(http.StatusPreconditionFailed)) {
			return false, fail("CLEANUP_UNSAFE", "object changed during cleanup")
		}
		_, err = s.dav.properties(ctx, target, 0)
	}
	if !errors.Is(err, httpFailure(404)) {
		return false, fail("COMMIT_UNCONFIRMED", "provider has not confirmed removal")
	}
	r.Cleared = true
	op.At = s.clock().UTC()
	op.Result = "original_cleared"
	op.Pending = []string{"backups", "independent_copies"}
	op.Proof = fingerprint([]any{op.Request, r.Ref, r.Rev, op.Result, op.At})
	book.Operations[op.Request] = op
	return true, s.save(ctx, book)
}

// Some WebDAV servers return ETags on GET but ignore If-Match on DELETE.
// Require a rejected stale delete AND a successful matching delete of a
// private probe in this directory before touching the retained object.
var strongETag = regexp.MustCompile(`^"[!#-~]+"$`)

func (s *service) checkConditionalDelete(ctx context.Context, dir string) error {
	test := path.Join(dir, ".oi-stage-"+unique())
	if err := s.dav.putBytes(ctx, test, []byte("{}")); err != nil {
		return err
	}
	res, err := s.dav.request(ctx, http.MethodGet, test, nil, 0, nil)
	if err != nil {
		return err
	}
	res.Body.Close()
	etag := res.Header.Get("ETag")
	if !strongETag.MatchString(etag) || len(res.Header.Values("ETag")) != 1 {
		return fail("CLEANUP_UNSAFE", "conditional deletion probe lacks a strong entity tag")
	}
	mismatch := `"` + unique() + `"`
	err = s.dav.command(ctx, http.MethodDelete, test, nil, 0, map[string]string{"If-Match": mismatch})
	if !errors.Is(err, httpFailure(http.StatusPreconditionFailed)) {
		return fail("CLEANUP_UNSAFE", "storage did not reject a stale conditional delete")
	}
	if err = s.dav.command(ctx, http.MethodDelete, test, nil, 0, map[string]string{"If-Match": etag}); err != nil {
		return err
	}
	if _, err = s.dav.properties(ctx, test, 0); !errors.Is(err, httpFailure(http.StatusNotFound)) {
		return fail("CLEANUP_UNSAFE", "storage did not confirm a matching conditional delete")
	}
	return nil
}
