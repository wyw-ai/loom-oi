package main

import (
	"context"
	"fmt"
	"slices"

	"github.com/wyw-ai/loom-oi/internal/packagesearch"
)

func (r release) matches(kind string, in map[string]any) bool {
	if kind != "" && r.Kind != kind {
		return false
	}
	for k, v := range map[string]string{"platform": r.Platform, "arch": r.Arch, "name": r.Name, "version": r.Version, "publisher": r.Publisher} {
		if want := str(in, k); want != "" && want != v {
			return false
		}
	}
	caps, _ := r.Manifest["capabilities"].([]any)
	cap := str(in, "capability")
	return cap == "" || slices.ContainsFunc(caps, func(v any) bool { return v == cap })
}

// A single word retains release-key order. Multi-word searches retain only
// the best page across all batches, so a later exact hit cannot be obscured
// by partial matches. Eligibility and pin resolution are independent.
func (c *catalog) search(ctx context.Context, kind string, in map[string]any, list bool, limit int) ([]release, string, error) {
	after := ""
	if list {
		after = str(in, "cursor")
	} else {
		limit = 100
	}
	query := packagesearch.Parse(str(in, "keyword"))
	ranked := list && query.Ranked()
	cursor := after
	batchSize := limit
	if ranked {
		cursor = ""
		batchSize = 100
	}
	page := make([]release, 0, limit)
	keys := make([]string, 0, limit)
	for {
		batch := c.releases
		if c.pg != nil {
			var err error
			batch, err = c.pg.selectBatch(ctx, kind, in, query.Terms(), cursor, batchSize)
			if err != nil {
				return nil, "", err
			}
		}
		for _, r := range batch {
			if !r.matches(kind, in) {
				continue
			}
			entry, caps := r.hints()
			score := query.Rank(r.Name, entry, caps)
			if score == 0 {
				continue
			}
			key := r.key()
			if ranked {
				key = fmt.Sprintf("%04d/%s", 9999-score, key)
			}
			if key <= after {
				continue
			}
			pos := len(keys)
			if ranked {
				pos, _ = slices.BinarySearch(keys, key)
				if pos >= limit {
					continue
				}
				if len(keys) == limit {
					keys = keys[:limit-1]
					page = page[:limit-1]
				}
			}
			page = slices.Insert(page, pos, r)
			keys = slices.Insert(keys, pos, key)
			if !ranked && len(page) == limit {
				return page, key, nil
			}
		}
		if c.pg == nil || len(batch) < batchSize {
			break
		}
		last := batch[len(batch)-1].key()
		if last <= cursor {
			return nil, "", errPG
		}
		cursor = last
	}
	next := ""
	if len(keys) > 0 {
		next = keys[len(keys)-1]
	}
	return page, next, nil
}
