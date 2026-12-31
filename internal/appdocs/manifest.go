package appdocs

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/wyw-ai/loom-oi/internal/protocol"
	"gopkg.in/yaml.v3"
)

// Manifest is the optional docs section of app.yaml. Neither it nor the
// index accepts inline text, runtime commands, or additional handlers.
type Manifest struct {
	Index       string   `yaml:"index,omitempty" json:"index,omitempty"`
	Action      string   `yaml:"action,omitempty" json:"action,omitempty"`
	Title       string   `yaml:"title,omitempty" json:"title,omitempty"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
	Keywords    []string `yaml:"keywords,omitempty" json:"keywords,omitempty"`
}

type indexFile struct {
	Title       string
	Description string
	Keywords    []string
	Documents   []struct {
		ID       string
		Title    string
		File     string
		Summary  string
		Keywords []string
		Actions  []string
	}
}

// Load reads only explicitly named package files. OIS receives an immutable
// snapshot of their content, never a path to resolve on a caller's behalf.
func Load(dir string, m *Manifest) (*protocol.Documentation, error) {
	if m == nil {
		return nil, nil
	}
	d := &protocol.Documentation{Action: m.Action}
	if m.Index != "" {
		if err := loadIndex(dir, m.Index, d); err != nil {
			return nil, fmt.Errorf("docs.index: %w", err)
		}
	}
	if m.Title != "" {
		d.Title = m.Title
	}
	if m.Description != "" {
		d.Description = m.Description
	}
	if m.Keywords != nil {
		d.Keywords = m.Keywords
	}
	if err := Validate(d); err != nil {
		return nil, err
	}
	return d, nil
}

func loadIndex(dir, name string, d *protocol.Documentation) error {
	if !strings.HasPrefix(name, "docs/") || !safePath(name, ".yaml", ".yml") {
		return errors.New("expected a relative YAML path under docs/")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	b, err := readFile(root, name, maxIndexBytes)
	if err != nil {
		return err
	}
	// yaml.v3 otherwise coerces scalars to strings and drops null list
	// entries. In particular, actions: null must not become unrestricted.
	var tree yaml.Node
	if !utf8.Valid(b) || yaml.Unmarshal(b, &tree) != nil || !stringLeaves(&tree) {
		return errors.New("expected UTF-8 YAML with string values and no aliases")
	}
	var index indexFile
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&index); err != nil {
		return err
	}
	if dec.Decode(new(yaml.Node)) != io.EOF {
		return errors.New("expected exactly one YAML document")
	}
	if len(index.Documents) == 0 || len(index.Documents) > maxDocuments {
		return fmt.Errorf("expected 1 to %d documents", maxDocuments)
	}
	if err := validateMetadata(index.Title, index.Description, index.Keywords); err != nil {
		return err
	}
	d.Title, d.Description, d.Keywords = index.Title, index.Description, index.Keywords
	remaining := maxTotalBytes
	for i, entry := range index.Documents {
		if !safePath(entry.File, ".md", ".txt") {
			return fmt.Errorf("document %d requires a relative Markdown or text file", i+1)
		}
		file := path.Join(path.Dir(name), entry.File)
		body, err := readFile(root, file, min(remaining, maxDocumentBytes))
		if err != nil {
			return fmt.Errorf("document %d: %w", i+1, err)
		}
		remaining -= len(body)
		d.Documents = append(d.Documents, protocol.Document{
			ID: entry.ID, Title: entry.Title, Summary: entry.Summary,
			Keywords: entry.Keywords, Actions: entry.Actions, Text: string(body),
		})
	}
	return nil
}

func stringLeaves(n *yaml.Node) bool {
	switch n.Kind {
	case yaml.MappingNode, yaml.SequenceNode, yaml.DocumentNode:
		for _, child := range n.Content {
			if !stringLeaves(child) {
				return false
			}
		}
		return true
	case yaml.ScalarNode:
		return n.Tag == "!!str"
	default:
		return false
	}
}

func safePath(name string, extensions ...string) bool {
	if !fs.ValidPath(name) || !filepath.IsLocal(name) || strings.ContainsAny(name, "\\:\x00?#") {
		return false
	}
	if ext := path.Ext(name); !slices.Contains(extensions, ext) || path.Base(name) == ext {
		return false
	}
	for part := range strings.SplitSeq(name, "/") {
		if strings.HasSuffix(part, ".") || strings.TrimSpace(part) != part {
			return false
		}
	}
	return true
}

// os.Root confines lookups even during concurrent edits. Also reject links
// that point inside the package, including links in intermediate directories.
func readFile(root *os.Root, name string, limit int) ([]byte, error) {
	local := filepath.FromSlash(name)
	for i, r := range local {
		if r != filepath.Separator {
			continue
		}
		st, err := root.Lstat(local[:i])
		if err != nil || !st.IsDir() {
			return nil, errors.New("expected package directories without links")
		}
	}
	st, err := root.Lstat(local)
	if err != nil || !st.Mode().IsRegular() {
		return nil, fmt.Errorf("expected regular package file %q", name)
	}
	if st.Size() > int64(limit) {
		return nil, fmt.Errorf("file %q exceeds %d bytes", name, limit)
	}
	f, err := root.Open(local)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(st, actual) {
		return nil, errors.New("package file changed during load")
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil || int64(len(b)) != st.Size() {
		return nil, errors.New("could not read complete package file")
	}
	return b, nil
}
