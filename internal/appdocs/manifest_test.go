package appdocs

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func writeDocsFile(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadDocumentation(t *testing.T) {
	dir := t.TempDir()
	const index = "docs/zh/index.yaml"
	const text = "# 示例\n读取：read\n"
	writeDocsFile(t, dir, index, `title: Index
description: 说明
keywords: [读取]
documents:
  - id: usage
    title: 用法
    file: guide/getting-started.md
    summary: 开始使用
    keywords: [快速]
    actions: [read]
  - {id: faq, title: FAQ, file: faq.txt}
`)
	writeDocsFile(t, dir, "docs/zh/guide/getting-started.md", text)
	writeDocsFile(t, dir, "docs/zh/faq.txt", "FAQ body")
	writeDocsFile(t, dir, "docs/zh/private.md", "unlisted")
	m := &Manifest{Index: index, Title: "Docs", Action: "docs"}
	got, err := Load(dir, m)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "Docs" || got.Description != "说明" || got.Keywords[0] != "读取" || got.Action != "docs" || len(got.Documents) != 2 {
		t.Fatalf("unexpected documentation: %+v", got)
	}
	doc := got.Documents[0]
	if doc.Text != text || doc.ID != "usage" || doc.Title != "用法" || doc.Summary != "开始使用" || doc.Keywords[0] != "快速" || doc.Actions[0] != "read" {
		t.Fatalf("unexpected document: %+v", doc)
	}
	data, err := json.Marshal(got)
	if err != nil || strings.Contains(string(data), "getting-started") || strings.Contains(string(data), "unlisted") {
		t.Fatalf("unexpected registration: %q, %v", data, err)
	}
	if got, err := Load(dir, nil); got != nil || err != nil {
		t.Fatal("a docs directory by itself cannot declare documentation")
	}
	if _, err := Load(dir, &Manifest{Action: "docs"}); err != nil {
		t.Fatal(err)
	}
}

func TestRejectInvalidDocumentationIndex(t *testing.T) {
	dir := t.TempDir()
	m := &Manifest{Index: "docs/index.yaml"}
	const good = "documents: [{id: topic, title: Title, file: item.md}]"
	writeDocsFile(t, dir, "docs/item.md", "test")
	for name, index := range map[string]string{
		"empty":       "documents: []",
		"extra yaml":  good + "\n---\n{}",
		"unknown":     good + "\naction: docs",
		"two keys":    good + "\n" + good,
		"missing id":  "documents: [{title: Title, file: item.md}]",
		"two ids":     "documents: [{id: x, title: Title, file: item.md}, {id: x, title: FAQ, file: item.md}]",
		"typo":        strings.Replace(good, "item.md", "item.md, action: read", 1),
		"scalar":      strings.Replace(good, "Title", "false", 1),
		"null":        strings.Replace(good, "item.md", "item.md, actions: null", 1),
		"null item":   strings.Replace(good, "item.md", "item.md, actions: [null]", 1),
		"empty list":  strings.Replace(good, "item.md", "item.md, actions: []", 1),
		"alias":       "keywords: &keys [read]\n" + strings.Replace(good, "item.md", "item.md, actions: *keys", 1),
		"inline text": strings.Replace(good, "item.md", "item.md, text: body", 1),
		"oversized":   good + strings.Repeat(" ", maxIndexBytes),
	} {
		t.Run(name, func(t *testing.T) {
			writeDocsFile(t, dir, m.Index, index)
			if _, err := Load(dir, m); err == nil {
				t.Fatal("invalid index accepted")
			}
		})
	}
	writeDocsFile(t, dir, m.Index, good)
	for _, text := range []string{"", "\xff", "nul\x00byte", strings.Repeat("x", maxDocumentBytes+1)} {
		writeDocsFile(t, dir, "docs/item.md", text)
		if _, err := Load(dir, m); err == nil {
			t.Fatalf("invalid document accepted (%d bytes)", len(text))
		}
	}
}

func TestRejectUnsafeDocumentationFiles(t *testing.T) {
	dir := t.TempDir()
	const index = "docs/index.yaml"
	const format = "documents: [{id: a, title: Guide, file: '%s'}]"
	writeDocsFile(t, dir, "docs/item.md", "manual")
	writeDocsFile(t, dir, "docs/secret.yaml", "unrelated")
	writeDocsFile(t, dir, "outside.md", "unrelated")
	writeDocsFile(t, dir, "index.yaml", fmt.Sprintf(format, "outside.md"))
	for _, file := range []string{
		"../outside.md", "sub/../item.md", "./item.md", "secret.yaml", "a.md:stream.md",
		"/root.md", filepath.Join(dir, "outside.md"), `..\outside.md`, "https://example.test/a.md",
	} {
		writeDocsFile(t, dir, index, fmt.Sprintf(format, file))
		if _, err := Load(dir, &Manifest{Index: index}); err == nil {
			t.Errorf("unsafe file accepted: %q", file)
		}
	}
	for _, name := range []string{"index.yaml", "docs/../index.yaml", "/docs/index.yaml", `docs\index.yaml`, "https://example.test/index.yaml"} {
		if _, err := Load(dir, &Manifest{Index: name}); err == nil {
			t.Errorf("unsafe index accepted: %q", name)
		}
	}
}

func TestRejectDocumentationLinks(t *testing.T) {
	dir := t.TempDir()
	writeDocsFile(t, dir, "docs/topics/body.md", "package")
	writeDocsFile(t, dir, "docs/topics/index.yaml", "documents: [{id: a, title: A, file: body.md}]")
	for _, item := range []string{"topics", "topics/body.md", "topics/index.yaml"} {
		from := filepath.Join(dir, "docs", item)
		if err := os.Symlink(from, filepath.Join(dir, "docs", "link-"+filepath.Base(item))); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	for _, name := range []string{"docs/link-index.yaml", "docs/link-topics/index.yaml"} {
		if _, err := Load(dir, &Manifest{Index: name}); err == nil {
			t.Fatalf("accepted a symlink: %q", name)
		}
	}
	writeDocsFile(t, dir, "docs/list.yaml", "documents: [{id: a, title: A, file: link-body.md}]")
	if _, err := Load(dir, &Manifest{Index: "docs/list.yaml"}); err == nil {
		t.Fatal("accepted a document symlink")
	}
}

func TestValidateRegistration(t *testing.T) {
	actions := []protocol.ActionInfo{{Name: "docs"}, {Name: "read"}}
	d := &protocol.Documentation{Action: "docs"}
	for i := 0; i < maxTotalBytes/maxDocumentBytes; i++ {
		d.Documents = append(d.Documents, protocol.Document{ID: fmt.Sprint(i), Title: "Guide", Text: strings.Repeat("a", maxDocumentBytes), Actions: []string{"read"}})
	}
	if err := Validate(d); err != nil {
		t.Fatal(err)
	}
	if err := ValidateActions(d, actions); err != nil {
		t.Fatal(err)
	}
	if ValidateActions(d, actions[1:]) == nil || ValidateActions(d, actions[:1]) == nil {
		t.Fatal("missing reference accepted")
	}
	doc := d.Documents[0]
	doc.ID, doc.Text = "extra", "x"
	for i, bad := range []protocol.Documentation{
		{}, {Action: "read"}, {Action: "docs", Title: "a\nb"},
		{Action: "docs", Description: strings.Repeat("d", 2049)},
		{Action: "docs", Keywords: []string{strings.Repeat("x", 129)}},
		{Documents: append(d.Documents, doc)},
		{Documents: make([]protocol.Document, maxDocuments+1)},
		{Action: "docs", Documents: []protocol.Document{{ID: "docs", Title: "Title", Text: "content"}}},
		{Documents: []protocol.Document{{ID: "a", Title: "Title", Text: "content", Actions: []string{"read", "read"}}}},
		{Documents: []protocol.Document{{ID: "a", Title: "Title", Text: "content", Actions: []string{"*"}}}},
	} {
		if err := Validate(&bad); err == nil {
			t.Errorf("accepted invalid docs case %d", i)
		}
	}
}
