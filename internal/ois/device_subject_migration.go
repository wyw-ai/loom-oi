package ois

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

type deviceSubjectPlan struct {
	InstanceID string `json:"instance_id"`
	Devices    []struct {
		Host string `json:"host_id"`
		From string `json:"from"`
		To   string `json:"to"`
	} `json:"devices"`
}

type DeviceSubjectMigrationOptions struct {
	DryRun         bool
	OnlinePostgres bool
}

// MigrateDeviceSubjects requires all replicas stopped and the local service
// lock held unless OnlinePostgres is explicitly requested. Never bootstrap
// state, start workers or reissue invitations.
func MigrateDeviceSubjects(cfg Config, raw []byte, opts DeviceSubjectMigrationOptions) ([]string, error) {
	var plan deviceSubjectPlan
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if len(raw) > protocol.MaxFrameBytes || protocol.ValidateJSON(raw) != nil || d.Decode(&plan) != nil ||
		!validID(plan.InstanceID) || len(plan.Devices) == 0 {
		return nil, errors.New("expected a JSON migration plan with instance_id and devices")
	}
	seen := map[string]bool{}
	for i, device := range plan.Devices {
		if !validID(device.Host) || seen[device.Host] || !subjectPart(device.From) || !subjectPart(device.To) || device.From == device.To {
			return nil, fmt.Errorf("devices[%d] requires a unique host_id and distinct valid from and to subjects", i)
		}
		seen[device.Host] = true
	}
	if opts.OnlinePostgres && (cfg.Core == nil || cfg.Core.DatabaseEnv == "") {
		return nil, errPostgresRequired
	}
	if cfg.Core != nil {
		return plan.migrateCatalog(cfg, opts)
	}
	path := cfg.Server.DataFile
	before, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	body, changed, err := plan.relabel(cfg, before)
	if err != nil || opts.DryRun || len(changed) == 0 {
		return changed, err
	}
	current, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(current, before) {
		return nil, errors.New("OIS state changed during migration")
	}
	return changed, writeStateFile(path, body)
}

func (plan deviceSubjectPlan) relabel(cfg Config, before []byte) ([]byte, []string, error) {
	var st persisted
	if protocol.ValidateJSON(before) != nil || decodeJSONNumbers(before, &st) != nil || st.InstanceID != plan.InstanceID {
		return nil, nil, errors.New("invalid OIS state or mismatched instance_id")
	}
	if err := validateState(st, cfg.Server); err != nil {
		return nil, nil, err
	}
	// Patch only the two server-owned fields. Preserve unrelated fields,
	// including opaque metadata, numeric values and future grant extensions.
	var doc map[string]any
	if err := decodeJSONNumbers(before, &doc); err != nil {
		return nil, nil, err
	}
	set := func(collection, id, field, from, to string) bool {
		rows, _ := doc[collection].(map[string]any)
		row, _ := rows[id].(map[string]any)
		if row[field] != from {
			return false
		}
		row[field] = to
		return true
	}
	changed := []string{}
	target := map[string]string{}
	for _, device := range plan.Devices {
		id := device.Host
		e, ch := st.DeviceEnrollments[id], st.Channels[id]
		if !e.enabled(cfg.DeviceInvites) || st.HostTokens[id] == "" || ch.ExpectedHostID != id ||
			len(ch.ManagementActions) != 0 || !slices.Contains(ch.ManagedApps, e.Policy.ManagedApp) {
			return nil, nil, fmt.Errorf("host %s has no active device enrollment", id)
		}
		target[id] = device.To
		if e.Subject == device.To {
			continue
		}
		if e.Subject != device.From || !set("device_enrollments", id, "subject", device.From, device.To) {
			return nil, nil, fmt.Errorf("host %s has an unexpected enrollment subject", id)
		}
		changed = append(changed, id)
	}
	for id, p := range st.Published {
		to, selected := target[p.Channel]
		if !selected || p.EnrollmentSubject == "" && !p.DeviceApp {
			continue
		}
		from := st.DeviceEnrollments[p.Channel].Subject
		if p.Host != p.Channel || p.EnrollmentSubject != from || !set("host_publications", id, "enrollment_subject", from, to) {
			return nil, nil, fmt.Errorf("inconsistent enrollment on publication %s", id)
		}
	}
	body, err := json.Marshal(doc)
	return body, changed, err
}

var errPostgresRequired = errors.New("--online-postgres requires Core with a PostgreSQL database URL")

func (plan deviceSubjectPlan) migrateCatalog(cfg Config, opts DeviceSubjectMigrationOptions) ([]string, error) {
	addr, err := cfg.Core.storageAddress(cfg.Server.DataFile)
	if err != nil {
		return nil, err
	}
	// storage.Open initializes the schema. Open only the existing database.
	driver := "pgx"
	if !strings.HasPrefix(addr, "postgres://") && !strings.HasPrefix(addr, "postgresql://") {
		if opts.OnlinePostgres {
			return nil, errPostgresRequired
		}
		driver = "sqlite"
		path, err := filepath.Abs(addr)
		if err != nil {
			return nil, err
		}
		mode := "rw"
		if opts.DryRun {
			mode = "ro"
		}
		path = "/" + strings.TrimPrefix(filepath.ToSlash(path), "/")
		addr = (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=" + mode}).String()
	}
	db, err := sql.Open(driver, addr)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ns := cfg.Core.Realm + "/" + cfg.Core.Endpoint
	if opts.OnlinePostgres {
		return plan.migrateOnlinePostgres(ctx, db, ns, cfg, opts.DryRun)
	}
	var revision int64
	var before []byte
	var online bool
	const recent = "EXISTS (SELECT 1 FROM loom_ois_instances WHERE ns=$1 AND seen>$2)"
	cutoff := time.Now().Add(-20 * time.Second).UnixMilli()
	err = db.QueryRowContext(ctx, "SELECT revision,body,"+recent+" FROM loom_ois_catalog WHERE ns=$1", ns, cutoff).Scan(&revision, &before, &online)
	if err != nil {
		return nil, fmt.Errorf("read existing OIS catalog: %w", err)
	}
	if online {
		return nil, errors.New("stop all OIS replicas before migration")
	}
	body, changed, err := plan.relabel(cfg, before)
	if err != nil || opts.DryRun || len(changed) == 0 {
		return changed, err
	}
	res, err := db.ExecContext(ctx, `UPDATE loom_ois_catalog SET body=$3,revision=revision+1
		WHERE ns=$1 AND revision=$4 AND body=$5 AND NOT `+recent, ns, cutoff, string(body), revision, string(before))
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return nil, errors.New("OIS catalog revision or replica presence changed during migration")
	}
	return changed, nil
}

// Validate a snapshot without a row lock. Only the final CAS competes with
// the normal revision-checked catalog writers. Every replica refreshes on
// the new revision, preserving the connected hosts' identities.
func (plan deviceSubjectPlan) migrateOnlinePostgres(ctx context.Context, db *sql.DB, ns string, cfg Config, dryRun bool) ([]string, error) {
	var revision int64
	var before []byte
	if err := db.QueryRowContext(ctx, "SELECT revision,body FROM loom_ois_catalog WHERE ns=$1", ns).Scan(&revision, &before); err != nil {
		return nil, errors.New("cannot read existing PostgreSQL OIS catalog for configured realm/endpoint")
	}
	body, changed, err := plan.relabel(cfg, before)
	if err != nil || dryRun || len(changed) == 0 {
		return changed, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, errors.New("cannot begin PostgreSQL catalog migration")
	}
	defer tx.Rollback()
	// Bound waiting on a busy catalog independently of client clock skew.
	if _, err = tx.ExecContext(ctx, "SET LOCAL lock_timeout = '400ms'"); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, "SET LOCAL statement_timeout = '1500ms'"); err != nil {
		return nil, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE loom_ois_catalog SET body=$2,revision=revision+1
		WHERE ns=$1 AND revision=$3 AND body=$4`, ns, string(body), revision, string(before))
	if err != nil {
		return nil, errors.New("online PostgreSQL catalog update failed or timed out; repeat dry-run")
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return nil, errors.New("OIS catalog changed during online migration; repeat dry-run")
	}
	if err := tx.Commit(); err != nil {
		return nil, errors.New("online migration commit unconfirmed; verify with dry-run")
	}
	return changed, nil
}
