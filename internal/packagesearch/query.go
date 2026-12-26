// Package packagesearch ranks distribution hints only. An installation must
// always resolve a specific package by kind, publisher, name and version.
package packagesearch

import (
	"slices"
	"strings"
	"unicode"
)

type Query struct {
	phrase string
	terms  []string
}

func Parse(keyword string) Query {
	q := Query{phrase: strings.ToLower(strings.TrimSpace(keyword))}
	for _, term := range strings.FieldsFunc(q.phrase, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune(",，、|;；/：:", r)
	}) {
		if !slices.Contains(q.terms, term) {
			q.terms = append(q.terms, term)
		}
		if len(q.terms) == 12 {
			break
		}
	}
	return q
}

// Terms supplies a coarse pre-filter for indexed catalogs.
func (q Query) Terms() []string {
	if !q.Ranked() {
		return []string{q.phrase}
	}
	return append([]string{q.phrase}, q.terms...)
}
func (q Query) Ranked() bool {
	return len(q.terms) > 1 || len(q.terms) == 1 && q.terms[0] != q.phrase
}

// Rank gives whole phrases precedence over individual words. Each distinct
// word counts once, with a tie break for package and entry names.
func (q Query) Rank(name, entry string, capabilities []string) int {
	if q.phrase == "" {
		return 1
	}
	name, entry = strings.ToLower(name), strings.ToLower(entry)
	caps := strings.ToLower(strings.Join(capabilities, "\n"))
	match := func(term string) int {
		switch {
		case name == term || entry == term:
			return 3
		case strings.Contains(name, term) || strings.Contains(entry, term):
			return 2
		case strings.Contains(caps, term):
			return 1
		}
		return 0
	}
	if score := match(q.phrase); score != 0 {
		return 1000 + score
	}
	if !q.Ranked() {
		return 0
	}
	score := 0
	for _, word := range q.terms {
		if value := match(word); value != 0 {
			// The bonus for an additional word exceeds the maximum
			// combined name preference across the other eleven words.
			score += value + 32
		}
	}
	return score
}
