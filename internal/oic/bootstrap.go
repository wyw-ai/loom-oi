package oic

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/wyw-ai/loom-oi/internal/packagesearch"
)

// A fixed distribution catalog belongs to one locally approved device grant.
// Neither a remote caller nor a package can register a new source. The CLI
// imports a verified snapshot into the profile, never a mutable URL or path
// to a manifest. ZIP files remain pinned individually.
type BootstrapRelease struct {
	Kind         string   `yaml:"kind" json:"kind"`
	Name         string   `yaml:"name" json:"name"`
	Version      string   `yaml:"version" json:"version"`
	Platform     string   `yaml:"platform" json:"platform"`
	Arch         string   `yaml:"arch" json:"arch"`
	URL          string   `yaml:"url" json:"url"`
	Size         int64    `yaml:"size_bytes" json:"size_bytes"`
	SHA256       string   `yaml:"sha256" json:"sha256"`
	Capabilities []string `yaml:"capabilities,omitempty" json:"capabilities,omitempty"`
	EntryApp     string   `yaml:"entry_app,omitempty" json:"entry_app,omitempty"`
}

func ReadBootstrapManifest(path, pin, publisher string) ([]BootstrapRelease, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, (1<<20)+1))
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	if len(raw) > 1<<20 || !strings.EqualFold(pin, hex.EncodeToString(sum[:])) {
		return nil, errors.New("bootstrap manifest size or SHA-256 mismatch")
	}
	var manifest struct {
		Version   int                `json:"version"`
		Publisher string             `json:"publisher"`
		Packages  []BootstrapRelease `json:"packages"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&manifest) != nil || dec.Decode(new(any)) != io.EOF || manifest.Version != 1 ||
		!projectID.MatchString(publisher) || manifest.Publisher != publisher || len(manifest.Packages) == 0 {
		return nil, errors.New("expected a version 1 bootstrap manifest for the selected publisher")
	}
	return manifest.Packages, validateBootstrap(manifest.Packages)
}

func validateBootstrap(items []BootstrapRelease) error {
	if len(items) > 256 {
		return errors.New("too many bootstrap packages")
	}
	seen := map[[5]string]bool{}
	for _, r := range items {
		_, numeric := numericRelease(r.Version)
		local := filepath.IsAbs(r.URL)
		if !projectID.MatchString(r.Name) || !projectID.MatchString(r.Platform) || !projectID.MatchString(r.Arch) || !numeric ||
			r.Kind != "app" && r.Kind != "bundle" || r.EntryApp != "" && (r.Kind != "bundle" || !projectID.MatchString(r.EntryApp)) ||
			!validDigest(r.SHA256) || r.SHA256 != strings.ToLower(r.SHA256) || r.Size <= 0 || r.Size > maxArtifactBytes ||
			len(r.Capabilities) > 32 || local && (!strings.EqualFold(filepath.Ext(r.URL), ".zip") || strings.HasPrefix(filepath.ToSlash(r.URL), "//")) ||
			!local && (!strings.HasPrefix(r.URL, "https://") || validEndpoint(r.URL) != nil) {
			return errors.New("invalid bootstrap release, platform or pinned ZIP")
		}
		for _, c := range r.Capabilities {
			if strings.TrimSpace(c) == "" || len(c) > 128 || strings.ContainsAny(c, "\r\n\x00") {
				return errors.New("invalid capability label")
			}
		}
		key := [5]string{r.Kind, r.Name, r.Version, r.Platform, r.Arch}
		if seen[key] {
			return errors.New("duplicate bootstrap release")
		}
		seen[key] = true
	}
	return nil
}

// '@' cannot occur in manual registry names. Keep bootstrap and live
// Registry identities distinct even if they mirror exactly the same bytes.
const bootstrapPrefix = "@bootstrap."

func bootstrapName(connection string) string { return bootstrapPrefix + connection }
func (s registrySource) isBootstrap() bool {
	return s.peer != nil && s.name == bootstrapName(s.peer.profile.Name) && s.peer.profile.AppManagement != nil
}

func (s registrySource) bootstrapCall(action string, in map[string]any) (map[string]any, error) {
	g := s.peer.profile.AppManagement
	matches := []any{}
	query := packagesearch.Parse(str(in, "keyword"))
	type candidate struct {
		rank int
		row  map[string]any
	}
	var ordered []candidate
	for _, r := range g.Bootstrap {
		score := query.Rank(r.Name, r.EntryApp, r.Capabilities)
		if r.Platform != runtime.GOOS || r.Arch != runtime.GOARCH || score == 0 {
			continue
		}
		row := map[string]any{"publisher": g.Publisher, "name": r.Name, "kind": r.Kind, "platform": r.Platform, "arch": r.Arch, "version": r.Version, "sha256": r.SHA256, "size_bytes": float64(r.Size), "deprecated": false}
		hit := true
		for _, k := range []string{"publisher", "name", "kind", "version", "platform", "arch"} {
			if v := str(in, k); v != "" && v != row[k] {
				hit = false
			}
		}
		if !hit {
			continue
		}
		if len(r.Capabilities) > 0 {
			row["capabilities"] = r.Capabilities
		}
		if r.EntryApp != "" {
			row["entry_app"] = r.EntryApp
		}
		if action == "resolve_package" {
			row["url"] = r.URL
		}
		ordered = append(ordered, candidate{score, row})
	}
	slices.SortStableFunc(ordered, func(a, b candidate) int { return cmp.Compare(b.rank, a.rank) })
	for _, c := range ordered {
		matches = append(matches, c.row)
	}
	if action == "resolve_package" {
		if len(matches) != 1 {
			return nil, errors.New("select one approved bootstrap package by kind, name and version")
		}
		return matches[0].(map[string]any), nil
	}
	if action != "search_packages" {
		return nil, errors.New("unsupported bootstrap operation")
	}
	offset := 0
	if v := str(in, "cursor"); v != "" {
		var err error
		offset, err = strconv.Atoi(v)
		if err != nil || offset < 0 || offset > len(matches) {
			return nil, errors.New("invalid bootstrap cursor")
		}
	}
	limit := 50
	if v, ok := integerValue(in["limit"]); ok && v >= 1 && v <= 100 {
		limit = int(v)
	}
	end := min(len(matches), offset+limit)
	out := map[string]any{"items": matches[offset:end], "source": "bootstrap"}
	if end < len(matches) {
		out["next_cursor"] = strconv.Itoa(end)
	}
	return out, nil
}

func (s registrySource) approvedBootstrap(r *RegistryOrigin, source, digest string) bool {
	if !s.isBootstrap() || !s.matches(r) || r.Publisher != s.peer.profile.AppManagement.Publisher {
		return false
	}
	for _, pkg := range s.peer.profile.AppManagement.Bootstrap {
		if pkg.Kind == r.Kind && pkg.Name == r.Package && pkg.EntryApp == r.EntryApp && pkg.Version == r.Version && pkg.Platform == runtime.GOOS && pkg.Arch == runtime.GOARCH && pkg.URL == source && pkg.SHA256 == digest && pkg.Size == r.Size {
			return true
		}
	}
	return false
}
