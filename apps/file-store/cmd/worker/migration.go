package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"path"
	"strings"
	"time"
)

// Migration is an offline operator command, never an OI action. A complete,
// explicitly approved inventory keeps a policy change from granting access to
// other namespaces, uncommitted bytes or previously restricted objects.
type migration struct {
	Config      config    `json:"config"`
	InstanceRef string    `json:"instance_ref"`
	Identity    string    `json:"identity"`
	Files       []fileRef `json:"file_refs"`
}

func migrateRetention(input io.Reader, output io.Writer) error {
	data, err := boundedRead(input, ledgerLimit)
	if err != nil {
		return err
	}
	var m migration
	if !json.Valid(data) || decode(data, &m) != nil || m.Config.Retention == nil || m.Config.Maintenance != nil ||
		strings.TrimSpace(m.InstanceRef) == "" || strings.TrimSpace(m.Identity) == "" || len(m.Files) == 0 {
		return fail("INVALID_ARGUMENT", "provide the file-store config with retention, the exact instance and identity, and all approved file_refs")
	}
	s, err := openService(m.Config)
	if err != nil {
		return err
	}
	defer s.root.Close()
	ns := namespace(s.store, m.InstanceRef, m.Identity)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	if err := s.migrate(ctx, ns, m.Files); err != nil {
		return err
	}
	return json.NewEncoder(output).Encode(map[string]any{"namespace": ns, "registered": len(m.Files)})
}

func (s *service) walkMetadata(ctx context.Context, ns, dir string, visit func(string) error) error {
	rows, err := s.dav.properties(ctx, path.Join(ns, "meta", dir), 1)
	if dir == "." && errors.Is(err, httpFailure(404)) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.Name == "." {
			continue
		}
		key := path.Join(dir, row.Name)
		if !validPath(row.Name, false) || !validPath(key, false) {
			return fail("INVALID_METADATA", "unexpected metadata path")
		}
		if row.Directory {
			err = s.walkMetadata(ctx, ns, key, visit)
		} else {
			err = visit(key)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *service) migrate(ctx context.Context, ns string, files []fileRef) error {
	// Operators must stop all writers for migration. Verify large payloads
	// outside the short publication lock, then recheck the complete inventory.
	approved := make(map[string]fileRef, len(files))
	for _, ref := range files {
		key, ok := strings.CutPrefix(ref.ID, ns+"/")
		if !ok || ref.Store != s.store || !validPath(key, false) {
			return fail("ACCESS_DENIED", "foreign file reference in migration")
		}
		if _, duplicate := approved[key]; duplicate {
			return fail("INVALID_ARGUMENT", "duplicate approved reference")
		}
		approved[key] = ref
	}
	approval := fingerprint([]any{ns, s.policy, approved})
	book, err := s.loadLedger(ctx, ns)
	if err != nil {
		return err
	}
	if book != nil {
		if book.Approval != approval {
			return fail("ALREADY_EXISTS", "retention ledger already exists; never reset existing restrictions")
		}
		// A lost reply or marker write may be retried with exactly the
		// approved references. Never rewrite the ledger or restore rights.
		return s.bind(ctx, ns)
	}
	for key, ref := range approved {
		entry, err := s.metadata(ctx, ns, key)
		if err != nil {
			return err
		}
		if entry.Ref != ref {
			return fail("INTEGRITY_ERROR", "approved reference differs from the committed object")
		}
		if _, err = s.verifyObject(ctx, path.Join(ns, "files", key), ref); err != nil {
			return err
		}
	}
	unlock, err := s.dav.commitLock(ctx, path.Join(ns, "commit.lock"))
	if err != nil {
		return err
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	book, err = s.loadLedger(ctx, ns)
	if err != nil {
		return err
	}
	if book != nil {
		return fail("ALREADY_EXISTS", "retention was enabled during migration")
	}
	book = s.newLedger(ns)
	book.Approval = approval
	now := s.clock().UTC()
	err = s.walkMetadata(ctx, ns, ".", func(key string) error {
		ref, ok := approved[key]
		if !ok {
			return fail("MIGRATION_REQUIRED", "incomplete inventory; check every existing receipt")
		}
		entry, err := s.metadata(ctx, ns, key)
		if err != nil {
			return err
		}
		if entry.Ref != ref {
			return fail("INTEGRITY_ERROR", "metadata changed during migration")
		}
		book.Items[key] = s.newItem(ref, now)
		delete(approved, key)
		return nil
	})
	if err != nil {
		return err
	}
	if len(approved) != 0 {
		return fail("INTEGRITY_ERROR", "missing commit metadata")
	}
	if err = s.save(ctx, book); err != nil {
		return err
	}
	return s.bind(ctx, ns)
}

// Verify the exact bytes, not just the length recorded by WebDAV. The ETag
// is taken from the same GET so cleanup can conditionally remove that version.
func (s *service) verifyObject(ctx context.Context, target string, ref fileRef) (string, error) {
	res, err := s.dav.request(ctx, "GET", target, nil, 0, nil)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(res.Body, ref.Size+1))
	if err != nil {
		return "", err
	}
	if n != ref.Size || hex.EncodeToString(hash.Sum(nil)) != ref.SHA {
		return "", fail("INTEGRITY_ERROR", "stored object differs from committed bytes")
	}
	if len(res.Header.Values("ETag")) != 1 {
		return "", nil
	}
	return res.Header.Get("ETag"), nil
}
