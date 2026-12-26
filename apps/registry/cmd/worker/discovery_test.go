package main

import (
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestBundleEntryDiscovery(t *testing.T) {
	type obj = map[string]any
	child := obj{"publisher": "lab", "name": "editor"}
	manifest := obj{"entry_app": "editor", "capabilities": []any{"Document.Editing", "排版", "bad\nlabel", 9}, "packages": []any{child}}
	items := []release{
		{Kind: "app", Name: "machine", Publisher: "lab", Version: "1"},
		{Kind: "bundle", Name: "automation", Publisher: "lab", Version: "1", Manifest: obj{"capabilities": []any{"devops", "machine"}}},
		{Kind: "bundle", Name: "toolkit", Publisher: "lab", Version: "1", Manifest: obj{"capabilities": []any{"devops manage machine"}}},
		{Kind: "bundle", Name: "annual", Publisher: "lab", Version: "1", Manifest: obj{"entry_app": "editor", "packages": []any{obj{"name": "editor", "publisher": "other"}}}},
		{Kind: "bundle", Name: "office", Publisher: "lab", Version: "1", Manifest: manifest},
	}
	check := func(t *testing.T, c catalog) {
		cursor := ""
		for _, expected := range []string{"toolkit", "automation", "machine"} {
			value, err := c.call(t.Context(), protocol.Frame{Handler: "search_packages", Input: obj{"keyword": "devops manage machine", "publisher": "lab", "limit": float64(1), "cursor": cursor}})
			if err != nil {
				t.Fatal(err)
			}
			result := value.(obj)
			rows := result["items"].([]obj)
			if len(rows) != 1 || rows[0]["name"] != expected || result["next_cursor"] == cursor {
				t.Fatalf("wanted %s, got %v", expected, result)
			}
			cursor = result["next_cursor"].(string)
		}
		rows, _, err := c.search(t.Context(), "bundle", obj{"keyword": "devops machine", "publisher": "other"}, true, 10)
		if err != nil || len(rows) != 0 {
			t.Fatal("query ignored publisher")
		}

		for _, q := range []string{"office", "EDITOR", "排版", "editing", "editor manage host", "语言 排版"} {
			value, err := c.call(t.Context(), protocol.Frame{Handler: "search_packages", Input: obj{"keyword": q, "limit": float64(1)}})
			if err != nil {
				t.Fatal(err)
			}
			rows := value.(obj)["items"].([]obj)
			if len(rows) != 1 || rows[0]["entry_app"] != "editor" || len(rows[0]["capabilities"].([]string)) != 2 || rows[0]["manifest"] != nil {
				t.Fatal(q, rows)
			}
		}
	}
	t.Run("local", func(t *testing.T) { check(t, catalog{releases: items}) })
	t.Run("postgres", func(t *testing.T) {
		file := os.Getenv("LOOM_OI_TEST_REGISTRY_DSN_FILE")
		if file == "" {
			t.Skip("requires an isolated PostgreSQL test database")
		}
		source := protocol.ID("test-")
		i, err := openPG(config{Source: source, PostgresDSNFile: file})
		if err != nil {
			t.Fatal(err)
		}
		defer i.pool.Close()
		defer func() {
			for _, q := range []string{"DELETE FROM loom_registry.releases WHERE source=$1", "DELETE FROM loom_registry.sources WHERE source=$1"} {
				if _, err := i.pool.Exec(t.Context(), q, source); err != nil {
					t.Error("test data cleanup failed")
				}
			}
		}()
		if err = i.write(t.Context(), func(tx pgx.Tx, _ string) error {
			for _, r := range items {
				if err := i.insert(t.Context(), tx, r); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		check(t, catalog{pg: i})
	})
	if entry, _ := items[3].hints(); entry != "" {
		t.Fatal("foreign child advertised as entry")
	}
	manifest["packages"] = []any{child, child}
	if entry, _ := items[4].hints(); entry != "" {
		t.Fatal("ambiguous entry")
	}
}
