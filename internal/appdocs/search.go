package appdocs

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// A Topic may be advertised at discovery time. Body text never goes in a catalog.
type Topic struct {
	App      string   `json:"app"`
	Doc      string   `json:"doc"`
	Target   string   `json:"target,omitempty"`
	Action   string   `json:"action,omitempty"`
	Actions  []string `json:"actions,omitempty"`
	Title    string   `json:"title"`
	Summary  string   `json:"summary,omitempty"`
	Keywords []string `json:"keywords,omitempty"`
	Revision string   `json:"revision"`
}

type Entry struct {
	Topic
	Body string
}

func NewEntry(t Topic, text string) Entry {
	meta, _ := json.Marshal(t)
	h := sha256.New()
	h.Write(meta)
	h.Write([]byte(text))
	t.Revision = fmt.Sprintf("%x", h.Sum(nil)[:12])
	return Entry{t, text}
}

type Scope struct {
	Instance   string   `json:"instance_ref"`
	Actions    []string `json:"actions"`
	Visible    []string `json:"visible_actions,omitempty"`
	StaticOnly bool     `json:"static_only,omitempty"`
}
type Request struct {
	Query   string  `json:"query,omitempty"`
	App     string  `json:"app,omitempty"`
	Doc     string  `json:"doc,omitempty"`
	Target  string  `json:"target,omitempty"`
	Section string  `json:"section,omitempty"`
	Before  *int    `json:"before,omitempty"`
	After   *int    `json:"after,omitempty"`
	Offset  *int    `json:"offset,omitempty"`
	Length  *int    `json:"length,omitempty"`
	Limit   *int    `json:"limit,omitempty"`
	Cursor  string  `json:"cursor,omitempty"`
	Scope   []Scope `json:"scope,omitempty"`
}

func value(n *int, fallback int) int {
	if n != nil {
		return *n
	}
	return fallback
}

func (q Request) Check() *protocol.Error {
	if len(q.Query) > 1024 || len(q.Section) > 768 || len(q.Doc) > 256 || len(q.App) > 256 || len(q.Target) > 512 || len(q.Cursor) > 8192 ||
		value(q.Limit, 4) < 1 || value(q.Limit, 4) > 10 || value(q.After, 0) < 0 || value(q.After, 0) > 1000 || value(q.Before, 0) < 0 || value(q.Before, 0) > 1000 ||
		value(q.Length, 1) < 1 || value(q.Length, 1) > 4000 || value(q.Offset, 0) < 0 {
		return protocol.Err("INVALID_REQUEST", "invalid docs parameter or range")
	}
	if (q.Offset != nil || q.Length != nil) && (q.Query != "" || q.Doc == "" || q.Section != "") || q.Section != "" && (q.Doc == "" || q.Query != "") {
		return protocol.Err("INVALID_REQUEST", "use doc with section or offset/length separately from query")
	}
	return nil
}

type Item struct {
	Topic
	Section    string `json:"section,omitempty"`
	Line       int    `json:"line,omitempty"`
	Text       string `json:"text,omitempty"`
	NextOffset int    `json:"next_offset,omitempty"`
}
type Page struct {
	Items  []Item `json:"items"`
	Cursor string `json:"cursor,omitempty"`
}
type span struct {
	title      string
	start, end int // byte offsets, always at UTF-8 boundaries
}

func headings(body string) []span {
	var parts []span
	var fence string
	pos := 0
	for raw := range strings.SplitAfterSeq(body, "\n") {
		line := strings.TrimSpace(raw)
		if fence != "" {
			if strings.HasPrefix(line, fence) && strings.Trim(line, fence[:1]) == "" {
				fence = ""
			}
		} else if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			fence = line[:len(line)-len(strings.TrimLeft(line, line[:1]))]
		} else if n := len(line) - len(strings.TrimLeft(line, "#")); n > 0 && n <= 6 && n < len(line) && line[n] == ' ' {
			if len(parts) == 0 && pos > 0 {
				parts = append(parts, span{"", 0, pos})
			}
			if len(parts) > 0 {
				parts[len(parts)-1].end = pos
			}
			parts = append(parts, span{strings.TrimSpace(line[n:]), pos, len(body)})
		}
		pos += len(raw)
	}
	if len(parts) == 0 {
		parts = append(parts, span{"", 0, len(body)})
	}
	return parts
}

func normalized(s string) string {
	return strings.Map(func(c rune) rune {
		if unicode.IsLetter(c) || unicode.IsDigit(c) {
			return unicode.ToLower(c)
		}
		return -1
	}, s)
}

// Match natural questions against publisher-provided phrases. Literal multi-word
// matches in a section also work without any language-specific tokenizer.
func rank(t Topic, key string) int {
	score := 0
	labels := append([]string{t.Doc, t.Title}, t.Keywords...)
	for _, label := range labels {
		part := normalized(label)
		if part == "" {
			continue
		}
		if part == key {
			return 200
		}
		if strings.Contains(key, part) && utf8.RuneCountInString(part) > 1 {
			score += 12 + min(20, utf8.RuneCountInString(part))
		} else if strings.Contains(part, key) {
			score = max(score, 9)
		}
	}
	if strings.Contains(normalized(t.Summary), key) {
		score += 5
	}
	if strings.Contains(key, normalized(t.App)) && t.Target != "" {
		score += 16
	}
	return score
}

type hit struct {
	entry   int
	section span
	score   int
	at      int
}

func hitsFor(e Entry, index int, terms []string, key string, preferWhole bool) []hit {
	meta := rank(e.Topic, key)
	var hits []hit
	for _, p := range headings(e.Body) {
		s := strings.ToLower(e.Body[p.start:p.end])
		at := strings.Index(s, terms[0])
		if at < 0 || !all(s, terms[1:]) {
			continue
		}
		score := meta + 10
		if strings.Contains(normalized(p.title), key) {
			score += 20
		}
		hits = append(hits, hit{index, p, score, utf8.RuneCountInString(s[:at])})
	}
	if meta >= 12 && e.Target == "" && utf8.RuneCountInString(e.Body) <= 2000 && preferWhole {
		return []hit{{index, span{e.Title, 0, len(e.Body)}, meta + 10, -1}}
	}
	if len(hits) == 0 && meta > 0 {
		hits = append(hits, hit{index, span{e.Title, 0, len(e.Body)}, meta, -1})
	}
	return hits
}
func all(s string, terms []string) bool {
	for _, term := range terms {
		if !strings.Contains(s, term) {
			return false
		}
	}
	return true
}

func lineAt(s string, pos int) int { return 1 + strings.Count(s[:pos], "\n") }

// Search receives only the caller's already filtered view. A cursor is a
// consistency check, never an authorization grant.
func Search(rows []Entry, q Request, identity string) (Page, *protocol.Error) {
	page := Page{Items: []Item{}}
	if err := q.Check(); err != nil {
		return page, err
	}
	cursor := q.Cursor
	q.Cursor = ""
	h := sha256.New()
	enc := json.NewEncoder(h)
	enc.Encode(identity)
	enc.Encode(q)
	terms := strings.Fields(strings.ToLower(q.Query))
	key := normalized(q.Query)
	if key == "" && len(terms) > 0 {
		key = q.Query
	}
	var hits []hit
	for i, e := range rows {
		if q.App != "" && q.App != e.App || q.Target != "" && q.Target != e.Target || q.Doc != "" && q.Doc != e.Doc {
			continue
		}
		enc.Encode(e.Topic)
		if len(terms) > 0 {
			hits = append(hits, hitsFor(e, i, terms, key, q.Before == nil && q.After == nil)...)
		} else if q.Section != "" {
			for _, p := range headings(e.Body) {
				if p.title == q.Section {
					hits = append(hits, hit{i, p, 0, 0})
				}
			}
		} else {
			hits = append(hits, hit{i, span{"", 0, len(e.Body)}, 0, 0})
		}
	}
	if len(hits) > 1 && len(terms) == 0 && q.Doc != "" {
		return page, protocol.Err("AMBIGUOUS_DOCUMENT", "specify the app, target and a unique heading")
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
	digest := fmt.Sprintf("%x", h.Sum(nil)[:16])
	start := 0
	read := q.Doc != "" && len(terms) == 0
	stale := protocol.Err("STALE_CURSOR", "document or query changed; start again without cursor")
	if cursor != "" {
		prefix, suffix, ok := strings.Cut(cursor, ".")
		n, err := strconv.Atoi(suffix)
		if !ok || prefix != digest || err != nil || n <= 0 || len(hits) == 0 || (!read && n >= len(hits)) {
			return page, stale
		}
		start = n
	}
	if read && len(hits) == 1 {
		match := hits[0]
		e := rows[match.entry]
		p := match.section
		chars := []rune(e.Body[p.start:p.end])
		if cursor == "" {
			start = value(q.Offset, 0)
		}
		if start > len(chars) {
			return page, stale
		}
		end := min(len(chars), start+value(q.Length, 2000))
		item := Item{Topic: e.Topic, Section: p.title, Line: lineAt(e.Body, p.start) + countNewlines(chars[:start]), Text: string(chars[start:end])}
		if end < len(chars) {
			item.NextOffset = end
			page.Cursor = digest + "." + strconv.Itoa(end)
		}
		page.Items = append(page.Items, item)
		return page, nil
	}
	budget := 5000
	for i := start; i < len(hits); i++ {
		if len(page.Items) == value(q.Limit, 4) || budget <= 0 {
			page.Cursor = digest + "." + strconv.Itoa(i)
			break
		}
		m := hits[i]
		e := rows[m.entry]
		p := m.section
		item := Item{Topic: e.Topic}
		if len(terms) > 0 {
			chars := []rune(e.Body[p.start:p.end])
			lo, hi := 0, min(len(chars), min(2000, budget))
			if m.at >= 0 {
				lo = max(0, m.at-value(q.Before, 100))
				hi = min(len(chars), m.at+utf8.RuneCountInString(terms[0])+value(q.After, 220))
				if hi-lo > budget && len(page.Items) > 0 {
					page.Cursor = digest + "." + strconv.Itoa(i)
					break
				}
			}
			item.Text = string(chars[lo:hi])
			item.Section = p.title
			item.Line = lineAt(e.Body, p.start) + countNewlines(chars[:lo])
			budget -= hi - lo
		}
		page.Items = append(page.Items, item)
	}
	return page, nil
}
func countNewlines(s []rune) int {
	n := 0
	for _, ch := range s {
		if ch == '\n' {
			n++
		}
	}
	return n
}
