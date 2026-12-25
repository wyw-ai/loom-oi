package filesystem

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"io/fs"
	"strings"
	"unicode"
)

// ZIP names are portable relative paths, even when created on Unix and
// opened on Windows. No archive entry ever names a file to read on the Host.
func portableEntry(name string) bool {
	if name == "." || !fs.ValidPath(name) || strings.ContainsAny(name, "\\:*?\"<>|") || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return false
	}
	for part := range strings.SplitSeq(name, "/") {
		if strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return false
		}
		base, _, _ := strings.Cut(part, ".")
		base = strings.TrimRight(strings.ToUpper(base), " ")
		switch base {
		case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
			return false
		}
		if strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT") {
			switch base[3:] {
			case "1", "2", "3", "4", "5", "6", "7", "8", "9", "¹", "²", "³":
				return false
			}
		}
	}
	return true
}

// The schema has already enforced the entry shape and count, create-only
// mode and mutual exclusion with text. Use a fixed DOS timestamp and STORE
// so identical parts in the same order give the same revision across Hosts.
func packageText(ctx context.Context, entries []any, limit int) ([]byte, *Failure) {
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	remaining := limit
	seen := make([]string, 0, len(entries))
	tooLarge := fail("FILE_TOO_LARGE", "archive exceeds write budget")
	for _, entry := range entries {
		if e := check(ctx); e != nil {
			return nil, e
		}
		item := entry.(Object)
		name, text := item["path"].(string), item["content"].(string)
		remaining -= len(name) + len(text)
		if remaining < 0 {
			return nil, tooLarge
		}
		if !portableEntry(name) {
			return nil, fail("INVALID_ARGUMENT", "expected portable relative ZIP paths")
		}
		// A file cannot also serve as a directory, in either input order.
		key := strings.ToLower(name) + "/"
		for _, prev := range seen {
			if strings.HasPrefix(prev, key) || strings.HasPrefix(key, prev) {
				return nil, fail("INVALID_ARGUMENT", "conflicting ZIP paths")
			}
		}
		seen = append(seen, key)
		if !textOK([]byte(text)) {
			return nil, fail("UNSUPPORTED_ENCODING", "ZIP content must be UTF-8 without NUL")
		}
		file, err := w.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store, ModifiedDate: 33})
		if err != nil {
			return nil, ioError(err)
		}
		if _, err = io.WriteString(file, text); err != nil {
			return nil, ioError(err)
		}
	}
	if err := w.Close(); err != nil {
		return nil, ioError(err)
	}
	if out.Len() > limit {
		return nil, tooLarge
	}
	return out.Bytes(), nil
}
