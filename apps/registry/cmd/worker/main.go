// Registry is an optional OIApp. Its read-only interface is separate from
// publication and never forwards an issuer credential to an artifact origin.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

type config struct {
	PostgresDSNFile string            `json:"postgres_dsn_file"`
	StateDir        string            `json:"state_dir"`
	Source          string            `json:"source"`
	Origins         []string          `json:"artifact_origins"`
	Publishers      map[string]string `json:"publishers"`
}
type ref struct {
	Store  string `json:"store"`
	FileID string `json:"file_id"`
	Size   int64  `json:"size_bytes"`
	SHA256 string `json:"sha256"`
}
type artifact struct {
	URL string `json:"url"`
	Ref ref    `json:"file_ref"`
}
type release struct {
	Kind       string         `json:"kind"`
	Publisher  string         `json:"publisher"`
	Name       string         `json:"name"`
	Version    string         `json:"version"`
	Platform   string         `json:"platform"`
	Arch       string         `json:"arch"`
	Manifest   map[string]any `json:"manifest"`
	Artifact   artifact       `json:"artifact_ref"`
	Deprecated bool           `json:"deprecated,omitempty"`
}

func (r release) key() string {
	return strings.Join([]string{r.Kind, r.Name, r.Publisher, r.Version, r.Platform, r.Arch}, "/")
}

type catalog struct {
	cfg      config
	path     string
	releases []release
	pg       *pgIndex
}

var tag = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.+-]{0,126}$")
var digest = regexp.MustCompile("^[0-9a-f]{64}$")
var handlers = []string{"search_packages", "search_bundles", "list_versions", "get_package", "get_bundle", "resolve_package", "publish_package", "publish_bundle", "deprecate_package"}

func str(m map[string]any, k string) string { s, _ := m[k].(string); return s }
func decode(raw any, target any) error {
	data, e := json.Marshal(raw)
	if e != nil {
		return e
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	return d.Decode(target)
}
func open(cfg config) (*catalog, error) {
	if !tag.MatchString(cfg.Source) || (cfg.PostgresDSNFile == "") == (cfg.StateDir == "") {
		return nil, errors.New("provide source and exactly one of postgres_dsn_file or state_dir")
	}
	if cfg.PostgresDSNFile != "" {
		pg, err := openPG(cfg)
		if err != nil {
			return nil, err
		}
		return &catalog{cfg: cfg, pg: pg}, nil
	}
	if os.Getenv("LOOM_OIC_REPLICA_ID") != "" {
		return nil, errors.New("Registry replicas require a shared postgres_dsn_file")
	}
	if !filepath.IsAbs(cfg.StateDir) {
		return nil, errors.New("provide source and an absolute private state_dir")
	}
	if err := os.MkdirAll(cfg.StateDir, 0700); err != nil {
		return nil, err
	}
	c := &catalog{cfg: cfg, path: filepath.Join(cfg.StateDir, "releases.json")}
	b, err := os.ReadFile(c.path)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil || json.Unmarshal(b, &c.releases) != nil {
		return nil, errors.New("unreadable Registry index")
	}
	return c, nil
}
func (c *catalog) save(next []release) error {
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(c.cfg.StateDir, ".index-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), c.path); err != nil {
		return err
	}
	c.releases = next
	return nil
}
func validateRef(a artifact, allowedOrigins []string) error {
	u, err := url.Parse(a.URL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback())) || (allowedOrigins != nil && !slices.Contains(allowedOrigins, u.Scheme+"://"+u.Host)) {
		return errors.New("artifact requires an approved downloadable HTTPS origin")
	}
	r := a.Ref
	if !tag.MatchString(r.Store) || r.FileID == "" || len(r.FileID) > 256 || r.Size < 1 || r.Size > 1<<30 || !digest.MatchString(r.SHA256) {
		return errors.New("invalid file_ref")
	}
	return nil
}
func (c *catalog) verify(ctx context.Context, a artifact) error {
	if len(c.cfg.Origins) == 0 {
		return errors.New("no artifact origins approved")
	}
	if err := validateRef(a, c.cfg.Origins); err != nil {
		return err
	}
	r := a.Ref
	req, err := http.NewRequestWithContext(ctx, "GET", a.URL, nil)
	if err != nil {
		return err
	}
	client := http.Client{Timeout: 40 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("no redirects") }}
	res, err := client.Do(req)
	if err != nil {
		return errors.New("artifact download failed")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return errors.New("artifact not readable")
	}
	sum := sha256.New()
	n, err := io.Copy(sum, io.LimitReader(res.Body, r.Size+1))
	if err != nil || n != r.Size || hex.EncodeToString(sum.Sum(nil)) != r.SHA256 {
		return errors.New("artifact does not match File Store receipt")
	}
	return nil
}

// Directory hints are never executable settings. Publish only bounded text
// and the single package explicitly designated as the Bundle entry.
func (r release) hints() (string, []string) {
	entry := ""
	if r.Kind == "bundle" {
		name := str(r.Manifest, "entry_app")
		children, _ := r.Manifest["packages"].([]any)
		if len(children) == 1 && tag.MatchString(name) {
			child, _ := children[0].(map[string]any)
			if str(child, "name") == name && str(child, "publisher") == r.Publisher {
				entry = name
			}
		}
	}
	raw, _ := r.Manifest["capabilities"].([]any)
	var caps []string
	for _, v := range raw {
		if c, ok := v.(string); ok && strings.TrimSpace(c) != "" && len(c) <= 128 && !strings.ContainsAny(c, "\r\n\x00") {
			caps = append(caps, c)
			if len(caps) == 32 {
				break
			}
		}
	}
	return entry, caps
}
func (c *catalog) describe(r release, full bool) map[string]any {
	out := map[string]any{"source": c.cfg.Source, "name": r.Name, "version": r.Version, "kind": r.Kind, "publisher": r.Publisher, "platform": r.Platform, "arch": r.Arch, "deprecated": r.Deprecated, "sha256": r.Artifact.Ref.SHA256, "size_bytes": r.Artifact.Ref.Size}
	entry, caps := r.hints()
	if entry != "" {
		out["entry_app"] = entry
	}
	if len(caps) > 0 {
		out["capabilities"] = caps
	}
	if full {
		out["manifest"] = r.Manifest
		out["file_ref"] = r.Artifact.Ref
		out["url"] = r.Artifact.URL
	}
	return out
}

func (c *catalog) repeat(item, prior release) (any, error) {
	item.Deprecated = prior.Deprecated
	a, _ := json.Marshal(item)
	b, _ := json.Marshal(prior)
	if !bytes.Equal(a, b) {
		return nil, protocol.Err("RELEASE_CONFLICT", "published versions are immutable")
	}
	return c.describe(prior, false), nil
}

func validatePins(item release, lookup func(string) (release, bool, error), historical bool) error {
	if item.Kind != "bundle" {
		return nil
	}
	children, _ := item.Manifest["packages"].([]any)
	if len(children) == 0 {
		return errors.New("missing pinned bundle packages")
	}
	names := map[string]bool{}
	for _, v := range children {
		entry, _ := v.(map[string]any)
		pin := release{Kind: "app", Name: str(entry, "name"), Version: str(entry, "version"), Publisher: str(entry, "publisher"), Platform: item.Platform, Arch: item.Arch}
		// A member inherits its Bundle's platform. Never silently discard an
		// explicitly conflicting lock while looking up a same-named package.
		for k, want := range map[string]string{"platform": item.Platform, "arch": item.Arch} {
			if value, present := entry[k]; present && value != want {
				return errors.New("bundle member platform mismatch")
			}
		}
		if !tag.MatchString(pin.Name) || !tag.MatchString(pin.Publisher) || !tag.MatchString(pin.Version) || names[pin.Name] {
			return errors.New("unresolved or duplicate bundle member")
		}
		dep, ok, err := lookup(pin.key())
		if err != nil {
			return err
		}
		if !ok || dep.key() != pin.key() || dep.Artifact.Ref.SHA256 != str(entry, "sha256") || (!historical && dep.Deprecated) {
			return errors.New("unresolved or deprecated bundle member")
		}
		names[pin.Name] = true
	}
	return nil
}

func (c *catalog) publish(ctx context.Context, publisher, kind string, in map[string]any) (any, error) {
	manifest, _ := in["manifest"].(map[string]any)
	item := release{Kind: kind, Publisher: publisher, Name: str(manifest, "name"), Version: str(manifest, "version"), Platform: str(manifest, "platform"), Arch: str(manifest, "arch"), Manifest: manifest}
	if !tag.MatchString(item.Name) || !tag.MatchString(item.Version) || !tag.MatchString(item.Platform) || !tag.MatchString(item.Arch) || str(manifest, "publisher") != "" && str(manifest, "publisher") != publisher {
		return nil, protocol.Err("INVALID_ARGUMENT", "expected name, version, platform, arch and matching publisher")
	}
	target := in["artifact_ref"]
	if target == nil {
		target = manifest["artifact_ref"]
	}
	if err := decode(target, &item.Artifact); err != nil {
		return nil, errors.New("invalid artifact reference")
	}
	if c.pg != nil {
		return c.publishPG(ctx, item)
	}
	find := func(key string) (release, bool, error) {
		for _, v := range c.releases {
			if v.key() == key {
				return v, true, nil
			}
		}
		return release{}, false, nil
	}
	if prior, ok, _ := find(item.key()); ok {
		return c.repeat(item, prior)
	}
	if err := validatePins(item, find, false); err != nil {
		return nil, err
	}
	if err := c.verify(ctx, item.Artifact); err != nil {
		return nil, err
	}
	next := append(slices.Clone(c.releases), item)
	sort.Slice(next, func(i, j int) bool { return next[i].key() < next[j].key() })
	if err := c.save(next); err != nil {
		return nil, err
	}
	return c.describe(item, false), nil
}
func (c *catalog) call(ctx context.Context, f protocol.Frame) (any, error) {
	in := f.Input
	action := f.Handler
	kind := str(in, "kind")
	if action == "publish_package" || action == "publish_bundle" || action == "deprecate_package" {
		publisher := c.cfg.Publishers[f.Context.AccessIdentity]
		if !tag.MatchString(publisher) || f.Context.InstanceRef == "" || strings.HasPrefix(f.Context.AccessIdentity, "anonymous:") {
			return nil, protocol.Err("FORBIDDEN", "no publication grant")
		}
		if action == "publish_package" {
			return c.publish(ctx, publisher, "app", in)
		}
		if action == "publish_bundle" {
			return c.publish(ctx, publisher, "bundle", in)
		}
		if kind == "" {
			kind = "app"
		}
		if c.pg != nil {
			return c.pg.deprecate(ctx, kind, publisher, str(in, "name"), str(in, "version"))
		}
		next := slices.Clone(c.releases)
		var n int
		for i, r := range next {
			if r.Kind == kind && r.Name == str(in, "name") && r.Version == str(in, "version") && r.Publisher == publisher {
				next[i].Deprecated = true
				n++
			}
		}
		if n == 0 {
			return nil, protocol.Err("NOT_FOUND", "no matching release")
		}
		return map[string]any{"deprecated": n}, c.save(next)
	}
	if action == "search_bundles" || action == "get_bundle" {
		kind = "bundle"
	}
	if action == "get_package" {
		kind = "app"
	}
	if !slices.Contains(handlers, action) {
		return nil, errors.New("unknown Registry action")
	}
	limit := 25
	if v, ok := in["limit"].(float64); ok {
		limit = int(v)
	}
	if limit < 1 || limit > 100 {
		return nil, errors.New("invalid page size")
	}
	list := action == "list_versions" || action == "search_packages" || action == "search_bundles"
	releases, next, err := c.search(ctx, kind, in, list, limit)
	if err != nil {
		return nil, err
	}
	rows := make([]map[string]any, 0, len(releases))
	for _, r := range releases {
		rows = append(rows, c.describe(r, false))
	}
	if list {
		out := map[string]any{"items": rows, "source": c.cfg.Source}
		if len(rows) == limit {
			out["next_cursor"] = next
		}
		return out, nil
	}
	if len(rows) == 0 {
		return nil, protocol.Err("NOT_FOUND", "no such release")
	}
	if len(rows) != 1 {
		return map[string]any{"source": c.cfg.Source, "candidates": rows}, nil
	}
	return c.describe(releases[0], true), nil
}

func run() error {
	if len(os.Args) > 1 {
		return migrationCommand(os.Args[1:])
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(nil, protocol.MaxFrameBytes)
	var f protocol.Frame
	if !scanner.Scan() || json.Unmarshal(scanner.Bytes(), &f) != nil || f.Type != "start" || f.Protocol != protocol.Version {
		return errors.New("missing start")
	}
	var cfg config
	if err := decode(f.Config, &cfg); err != nil {
		return err
	}
	c, err := open(cfg)
	if err != nil {
		return err
	}
	if c.pg != nil {
		defer c.pg.pool.Close()
	}
	enc := json.NewEncoder(os.Stdout)
	if err := enc.Encode(protocol.Frame{Type: "ready", Protocol: 1, Handlers: handlers}); err != nil {
		return err
	}
	for scanner.Scan() {
		var req protocol.Frame
		if json.Unmarshal(scanner.Bytes(), &req) != nil || req.CallID == "" {
			return errors.New("invalid request")
		}
		if req.Type != "invoke" {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
		value, err := c.call(ctx, req)
		cancel()
		reply := protocol.ResultFrame(req.CallID, value)
		if err != nil {
			var failure *protocol.Error
			if !errors.As(err, &failure) {
				failure = protocol.Err("REGISTRY_ERROR", err.Error())
			}
			reply = protocol.Frame{Type: "error", CallID: req.CallID, Error: failure}
		}
		if err := enc.Encode(reply); err != nil {
			return err
		}
	}
	return scanner.Err()
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
