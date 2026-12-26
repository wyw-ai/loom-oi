package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// No worker caches a PG snapshot. Each statement sees the committed catalog.
// The namespace row serializes short writes, never downloads or lookups.
type pgIndex struct {
	pool   *pgxpool.Pool
	source string
}

const schema = `
CREATE SCHEMA IF NOT EXISTS loom_registry;
CREATE TABLE IF NOT EXISTS loom_registry.sources (
    source text COLLATE "C" PRIMARY KEY,
    imported_sha256 text
);
CREATE TABLE IF NOT EXISTS loom_registry.releases (
    source text COLLATE "C" NOT NULL REFERENCES loom_registry.sources,
    release_key text COLLATE "C" NOT NULL,
    item jsonb NOT NULL,
    PRIMARY KEY (source, release_key)
);
`

var errPG = errors.New("Registry PostgreSQL index unavailable")

func openPG(cfg config) (*pgIndex, error) {
	if !tag.MatchString(cfg.Source) || !filepath.IsAbs(cfg.PostgresDSNFile) {
		return nil, errors.New("expected source and absolute postgres_dsn_file")
	}
	raw, err := os.ReadFile(cfg.PostgresDSNFile)
	if err != nil || len(raw) > 65536 || len(strings.TrimSpace(string(raw))) == 0 {
		return nil, errors.New("cannot read Registry PostgreSQL configuration")
	}
	settings, err := pgxpool.ParseConfig(strings.TrimSpace(string(raw)))
	if err != nil {
		return nil, errors.New("invalid Registry PostgreSQL configuration")
	}
	settings.MaxConns = 2
	settings.MinConns = 0
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(ctx, settings)
	if err != nil {
		return nil, errPG
	}
	i := &pgIndex{pool: pool, source: cfg.Source}
	if err := i.initialize(ctx); err != nil {
		pool.Close()
		return nil, errPG
	}
	return i, nil
}

func (i *pgIndex) initialize(ctx context.Context) error {
	tx, err := i.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// PostgreSQL does not serialize concurrent CREATE TABLE IF NOT EXISTS.
	if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(14287991,1)"); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, schema); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "INSERT INTO loom_registry.sources(source) VALUES ($1) ON CONFLICT DO NOTHING", i.source); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "SELECT release_key,item FROM loom_registry.releases LIMIT 0"); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (i *pgIndex) write(ctx context.Context, fn func(pgx.Tx, string) error) error {
	tx, err := i.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return errPG
	}
	defer tx.Rollback(ctx)
	var imported string
	if err = tx.QueryRow(ctx, "SELECT coalesce(imported_sha256,'') FROM loom_registry.sources WHERE source=$1 FOR UPDATE", i.source).Scan(&imported); err != nil {
		return errPG
	}
	if err = fn(tx, imported); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return errPG
	}
	return nil
}

type reader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func (i *pgIndex) get(ctx context.Context, db reader, key string) (release, bool, error) {
	var r release
	err := db.QueryRow(ctx, "SELECT item FROM loom_registry.releases WHERE source=$1 AND release_key=$2", i.source, key).Scan(&r)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, false, nil
	}
	if err != nil || r.key() != key {
		return release{}, false, errPG
	}
	return r, true, nil
}
func (i *pgIndex) insert(ctx context.Context, tx pgx.Tx, item release) error {
	_, err := tx.Exec(ctx, "INSERT INTO loom_registry.releases(source,release_key,item) VALUES($1,$2,$3)", i.source, item.key(), item)
	if err != nil {
		return errPG
	}
	return nil
}

func (c *catalog) publishPG(ctx context.Context, item release) (any, error) {
	i := c.pg
	if prior, ok, err := i.get(ctx, i.pool, item.key()); err != nil {
		return nil, err
	} else if ok {
		return c.repeat(item, prior)
	}
	if err := c.verify(ctx, item.Artifact); err != nil {
		return nil, err
	}
	var answer any
	err := i.write(ctx, func(tx pgx.Tx, _ string) error {
		find := func(key string) (release, bool, error) { return i.get(ctx, tx, key) }
		prior, ok, err := find(item.key())
		if err != nil {
			return err
		}
		if ok {
			answer, err = c.repeat(item, prior)
			return err
		}
		if err = validatePins(item, find, false); err != nil {
			return err
		}
		if err = i.insert(ctx, tx, item); err != nil {
			return err
		}
		answer = c.describe(item, false)
		return nil
	})
	return answer, err
}

func (i *pgIndex) deprecate(ctx context.Context, kind, publisher, name, version string) (any, error) {
	var count int64
	err := i.write(ctx, func(tx pgx.Tx, _ string) error {
		r, err := tx.Exec(ctx, `UPDATE loom_registry.releases SET item=jsonb_set(item,'{deprecated}','true')
            WHERE source=$1 AND item->>'kind'=$2 AND item->>'publisher'=$3 AND item->>'name'=$4 AND item->>'version'=$5`,
			i.source, kind, publisher, name, version)
		if err != nil {
			return errPG
		}
		count = r.RowsAffected()
		if count == 0 {
			return protocol.Err("NOT_FOUND", "no matching release")
		}
		return nil
	})
	return map[string]any{"deprecated": count}, err
}

func (i *pgIndex) selectBatch(ctx context.Context, kind string, in map[string]any, keywords []string, cursor string, count int) ([]release, error) {
	filter := map[string]any{}
	for _, k := range []string{"platform", "arch", "name", "version", "publisher"} {
		if v := str(in, k); v != "" {
			filter[k] = v
		}
	}
	if kind != "" {
		filter["kind"] = kind
	}
	if cap := str(in, "capability"); cap != "" {
		filter["manifest"] = map[string]any{"capabilities": []string{cap}}
	}
	// Release names permit ASCII only. C ordering matches the existing cursor.
	raw, err := json.Marshal(filter)
	if err != nil {
		return nil, errPG
	}
	rows, err := i.pool.Query(ctx, `SELECT item FROM loom_registry.releases
        WHERE source=$1 AND release_key>$2 AND item @> $3::jsonb AND EXISTS (
            SELECT 1 FROM unnest($4::text[]) AS q(term) WHERE
            strpos(lower((item->>'name') COLLATE "C"),q.term)>0
            OR strpos(lower(item->'manifest'->>'entry_app'),q.term)>0
            OR EXISTS (SELECT 1 FROM jsonb_array_elements_text(
                CASE WHEN jsonb_typeof(item->'manifest'->'capabilities')='array'
                THEN item->'manifest'->'capabilities' ELSE '[]'::jsonb END
            ) cap WHERE strpos(lower(cap),q.term)>0))
        ORDER BY release_key LIMIT $5`, i.source, cursor, raw, keywords, count)
	if err != nil {
		return nil, errPG
	}
	defer rows.Close()
	var result []release
	for rows.Next() {
		var r release
		if err = rows.Scan(&r); err != nil {
			return nil, errPG
		}
		result = append(result, r)
	}
	if rows.Err() != nil {
		return nil, errPG
	}
	return result, nil
}
