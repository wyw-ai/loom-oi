package filesystem

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestCreateDocumentArchive(t *testing.T) {
	s, dir := newService(t, Object{"read_only": false})
	parts := []any{
		Object{"path": "[Content_Types].xml", "content": `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>`},
		Object{"path": "_rels/.rels", "content": `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/></Relationships>`},
		Object{"path": "word/document.xml", "content": `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>测试简历</w:t></w:r></w:p></w:body></w:document>`},
	}
	in := Object{"path": "out/简历.docx", "zip_entries": parts, "create_parents": true}
	rc := ok(t, s, "write_file", in)
	b, err := os.ReadFile(filepath.Join(dir, "out", "简历.docx"))
	if err != nil {
		t.Fatal(err)
	}
	if rc["state"] != "applied" || rc["bytes_written"] != len(b) || rc["created"] != true || rc["revision"] != revision(b) {
		t.Fatalf("bad archive receipt: %v", rc)
	}
	reader, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	if len(reader.File) != len(parts) {
		t.Fatalf("got %d parts", len(reader.File))
	}
	for i, f := range reader.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(r)
		r.Close()
		part := parts[i].(Object)
		if err != nil || f.Name != part["path"] || string(body) != part["content"] {
			t.Fatalf("incorrect part %d: %s, %v", i, f.Name, err)
		}
	}
	wantError(t, s, "write_file", in, "FILE_EXISTS")
	wantError(t, s, "write_file", Object{"path": in["path"], "mode": "replace", "expected_revision": rc["revision"], "content": "text"}, "UNSUPPORTED_ENCODING")
	in["path"] = "another.docx"
	in["mode"] = "create"
	if again := ok(t, s, "write_file", in); again["revision"] != rc["revision"] {
		t.Fatalf("same parts changed revision: %v", again)
	}
}

func TestArchiveInputs(t *testing.T) {
	s, dir := newService(t, Object{"read_only": false, "limits": Object{"max_write_bytes": 1024}})
	part := Object{"path": "folder/file", "content": "a"}
	parts := []any{part}
	many := make([]any, 129)
	for i := range many {
		many[i] = Object{"path": strconv.Itoa(i), "content": ""}
	}
	for _, in := range []Object{
		{"path": "file"},
		{"path": "file", "content": "", "zip_entries": parts},
		{"path": "file", "zip_entries": parts, "mode": "replace", "expected_revision": revision([]byte("old"))},
		{"path": "file", "zip_entries": parts, "expected_revision": revision([]byte("old"))},
		{"path": "file", "zip_entries": []any{}},
		{"path": "file", "zip_entries": many},
		{"path": "file", "zip_entries": []any{Object{"path": "folder/file"}}},
	} {
		wantError(t, s, "write_file", in, "INVALID_ARGUMENT")
	}
	for _, path := range []string{".", "../a", "/server", "a//b", "a/b/../c", "a/.", "a/", "C:/test", "a\\b", "file:stream", "a\nb", "NUL.txt", "COM1", "LPT².txt", "x. ", "folder/File", "folder", "folder/file/child"} {
		in := Object{"path": "new/file.zip", "create_parents": true, "zip_entries": []any{part, Object{"path": path, "content": "b"}}}
		wantError(t, s, "write_file", in, "INVALID_ARGUMENT")
	}
	for _, tc := range []struct{ body, code string }{
		{"x\x00", "UNSUPPORTED_ENCODING"},
		{strings.Repeat("大", 400), "FILE_TOO_LARGE"},
		{strings.Repeat("a", 1000), "FILE_TOO_LARGE"}, // Fits only without ZIP headers.
	} {
		in := Object{"path": "new/file.zip", "create_parents": true, "zip_entries": []any{Object{"path": "one", "content": tc.body}}}
		wantError(t, s, "write_file", in, tc.code)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("unexpected disk changes: %v %v", entries, err)
	}
}

func TestScopedArchive(t *testing.T) {
	in := Object{"path": "a.zip", "zip_entries": []any{Object{"path": "作品/文字.txt", "content": "hello"}}}
	ro, _ := newService(t, Object{"read_only": true})
	wantError(t, ro, "write_file", in, "READ_ONLY")
	s, dir := newService(t, Object{"read_only": false})
	sub := "dir_" + strings.Repeat("a", 32)
	if err := os.Mkdir(filepath.Join(dir, sub), 0700); err != nil {
		t.Fatal(err)
	}
	binding := Object{"directory": sub, "binding": strings.Repeat("1", 64)}
	q := Request{ID: "create", Handler: "write_file", Identity: "managed:agent", Input: in}
	if _, e := s.ScopedCall(context.Background(), q, binding); e != nil {
		t.Fatal(e)
	}
	if _, err := os.Stat(filepath.Join(dir, sub, "a.zip")); err != nil {
		t.Fatal(err)
	}
	in["path"] = "../a.zip"
	if _, e := s.ScopedCall(context.Background(), q, binding); e == nil || e.Code != "PATH_OUTSIDE_ROOT" {
		t.Fatalf("escaped scope: %v", e)
	}
	if _, err := os.Stat(filepath.Join(dir, "a.zip")); !os.IsNotExist(err) {
		t.Fatalf("unexpected parent file: %v", err)
	}
}
