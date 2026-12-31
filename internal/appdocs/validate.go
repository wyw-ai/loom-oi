// Package appdocs validates and loads bounded, package-supplied documentation.
package appdocs

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

const (
	maxIndexBytes    = 64 << 10
	maxDocumentBytes = 64 << 10
	maxTotalBytes    = 256 << 10
	maxDocuments     = 64
)

func validText(s string, limit int, multiline bool) bool {
	if len(s) > limit || !utf8.ValidString(s) || strings.TrimSpace(s) == "" {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) && !(multiline && (r == '\n' || r == '\r' || r == '\t')) {
			return false
		}
	}
	return true
}

func validateMetadata(title, description string, keywords []string) error {
	if title != "" && !validText(title, 256, false) {
		return errors.New("invalid title (limit 256 bytes)")
	}
	if description != "" && !validText(description, 2048, true) {
		return errors.New("invalid description or summary (limit 2048 bytes)")
	}
	if len(keywords) > 32 {
		return errors.New("at most 32 keywords are allowed")
	}
	for _, keyword := range keywords {
		if !validText(keyword, 128, false) {
			return errors.New("invalid keyword (limit 128 bytes)")
		}
	}
	return nil
}

// Validate checks the same content limits for local packages and remote registrations.
func Validate(d *protocol.Documentation) error {
	if d == nil {
		return nil
	}
	if d.Action != "" && d.Action != "docs" {
		return errors.New("docs.action must be docs")
	}
	if len(d.Documents) == 0 && d.Action == "" {
		return errors.New("docs requires an index or action")
	}
	if len(d.Documents) > maxDocuments {
		return fmt.Errorf("docs exceeds %d documents", maxDocuments)
	}
	if err := validateMetadata(d.Title, d.Description, d.Keywords); err != nil {
		return err
	}
	ids := make(map[string]bool, len(d.Documents))
	total := 0
	for i, doc := range d.Documents {
		if !protocol.ValidIdentifier(doc.ID) || doc.ID == d.Action || ids[doc.ID] || doc.Title == "" {
			return fmt.Errorf("document %d requires a unique id and title", i+1)
		}
		ids[doc.ID] = true
		if err := validateMetadata(doc.Title, doc.Summary, doc.Keywords); err != nil {
			return fmt.Errorf("document %s: %w", doc.ID, err)
		}
		if doc.Actions != nil && (len(doc.Actions) == 0 || len(doc.Actions) > 64) {
			return fmt.Errorf("document %s: actions must contain 1 to 64 names", doc.ID)
		}
		seen := map[string]bool{}
		for _, action := range doc.Actions {
			if !protocol.ValidIdentifier(action) || seen[action] {
				return fmt.Errorf("document %s: invalid or duplicate action", doc.ID)
			}
			seen[action] = true
		}
		if !validText(doc.Text, maxDocumentBytes, true) {
			return fmt.Errorf("document %s requires UTF-8 text (limit %d bytes)", doc.ID, maxDocumentBytes)
		}
		total += len(doc.Text)
		if total > maxTotalBytes {
			return fmt.Errorf("docs exceeds %d bytes of text", maxTotalBytes)
		}
	}
	return nil
}

// ValidateActions verifies references against the registered App. Publication and
// caller grants are checked separately when resolving a specific instance.
func ValidateActions(d *protocol.Documentation, actions []protocol.ActionInfo) error {
	if d == nil {
		return nil
	}
	declared := make(map[string]bool, len(actions))
	for _, action := range actions {
		declared[action.Name] = true
	}
	if d.Action != "" && !declared[d.Action] {
		return errors.New("docs.action requires a declared docs action")
	}
	for _, doc := range d.Documents {
		for _, action := range doc.Actions {
			if !declared[action] {
				return fmt.Errorf("document %s: undeclared action %q", doc.ID, action)
			}
		}
	}
	return nil
}
