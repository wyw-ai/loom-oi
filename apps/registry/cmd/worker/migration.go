package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"
)

func migrationCommand(args []string) error {
	usage := errors.New("usage: oiapp-registry migrate --source NAME --postgres-dsn-file PATH --index PATH")
	if len(args) == 0 || args[0] != "migrate" {
		return usage
	}
	var cfg config
	var index string
	flags := flag.NewFlagSet("migrate", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&cfg.Source, "source", "", "Registry source")
	flags.StringVar(&cfg.PostgresDSNFile, "postgres-dsn-file", "", "database configuration")
	flags.StringVar(&index, "index", "", "frozen releases.json")
	if flags.Parse(args[1:]) != nil || flags.NArg() != 0 || !filepath.IsAbs(index) {
		return usage
	}
	raw, err := os.ReadFile(index)
	if err != nil {
		return errors.New("cannot read snapshot")
	}
	releases, err := snapshot(raw)
	if err != nil {
		return err
	}
	db, err := openPG(cfg)
	if err != nil {
		return err
	}
	defer db.pool.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	sum := sha256.Sum256(raw)
	hash := hex.EncodeToString(sum[:])
	result := "imported"
	err = db.write(ctx, func(tx pgx.Tx, prior string) error {
		if prior == hash {
			result = "already_imported"
			return nil
		}
		var used bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM loom_registry.releases WHERE source=$1)", cfg.Source).Scan(&used); err != nil {
			return errPG
		}
		if prior != "" || used {
			return errors.New("migration requires an empty source or the identical original snapshot")
		}
		for _, r := range releases {
			if err := db.insert(ctx, tx, r); err != nil {
				return err
			}
		}
		// Read back before committing both the imported rows and the marker.
		for _, r := range releases {
			var equal bool
			if err := tx.QueryRow(ctx, "SELECT item = $3::jsonb FROM loom_registry.releases WHERE source=$1 AND release_key=$2", cfg.Source, r.key(), r).Scan(&equal); err != nil || !equal {
				return errPG
			}
		}
		_, err := tx.Exec(ctx, "UPDATE loom_registry.sources SET imported_sha256=$2 WHERE source=$1", cfg.Source, hash)
		if err != nil {
			return errPG
		}
		return nil
	})
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"source": cfg.Source, "status": result, "releases": len(releases), "sha256": hash})
}

// Refuse malformed or lossy transformations. Historical pins may point to
// deprecated releases; no fresh grants, downloads, or mutations of the input.
func snapshot(raw []byte) ([]release, error) {
	var items []release
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	decoder.UseNumber()
	invalid := errors.New("invalid Registry snapshot")
	if decoder.Decode(&items) != nil || items == nil || decoder.Decode(new(any)) != io.EOF {
		return nil, invalid
	}
	byKey := make(map[string]release, len(items))
	for _, r := range items {
		if (r.Kind != "app" && r.Kind != "bundle") || !tag.MatchString(r.Publisher) || validateRef(r.Artifact, nil) != nil {
			return nil, invalid
		}
		for k, v := range map[string]string{"name": r.Name, "version": r.Version, "platform": r.Platform, "arch": r.Arch} {
			if !tag.MatchString(v) || str(r.Manifest, k) != v {
				return nil, invalid
			}
		}
		if p := str(r.Manifest, "publisher"); p != "" && p != r.Publisher {
			return nil, invalid
		}
		if _, ok := byKey[r.key()]; ok {
			return nil, errors.New("duplicate release in Registry snapshot")
		}
		byKey[r.key()] = r
	}
	lookup := func(key string) (release, bool, error) { r, ok := byKey[key]; return r, ok, nil }
	for _, r := range items {
		if err := validatePins(r, lookup, true); err != nil {
			return nil, err
		}
	}
	return items, nil
}
