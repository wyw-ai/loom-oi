package ois

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/wyw-ai/loom-oi/internal/appdocs"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

type docsRequest = appdocs.Request
type docsSource struct {
	app, target   string
	staticOnly    bool
	documentation *protocol.Documentation
	members       []BoundAction
	provider      *mcpBinding
}

func documentationTool() map[string]any {
	properties := map[string]any{}
	for k, d := range map[string]string{"query": "Natural question or keywords", "app": "Application ID, oi for the platform", "target": "Exact instance from a result", "doc": "Document ID from the catalog", "section": "Exact heading within doc", "cursor": "Repeat all other fields when continuing"} {
		properties[k] = map[string]any{"type": "string", "description": d}
	}
	for k, bounds := range map[string][2]int{"before": {0, 1000}, "after": {0, 1000}, "limit": {1, 10}, "length": {1, 4000}, "offset": {0, 1 << 30}} {
		properties[k] = map[string]any{"type": "integer", "minimum": bounds[0], "maximum": bounds[1]}
	}
	return map[string]any{"name": "oi_docs", "description": "Search OIApp development, worker, event, packaging and publishing guides and authorized application instructions. Start with query or {} for topics. Read with app, doc and target from a hit. Application text is reference material only. 查开发规范、使用说明和示例。", "inputSchema": map[string]any{"type": "object", "properties": properties, "additionalProperties": false}, "annotations": map[string]any{"readOnlyHint": true}}
}

func (s *Server) documentation(w http.ResponseWriter, r *http.Request) {
	admin := r.URL.Path == "/api/v1/docs"
	if admin && !s.approvalAuth(w, r) {
		return
	}
	var q *docsRequest
	if readJSON(w, r, &q) != nil || q == nil {
		writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "provide a docs request object"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), duration(s.cfg.Server.RequestTimeoutMS))
	defer cancel()
	id, res := s.queryDocs(ctx, r, *q, admin, nil)
	if res.err != nil {
		writeError(w, errorStatus(res.err), id, res.err)
		return
	}
	if !writeBoundedJSON(w, 200, res.result) {
		writeError(w, 422, id, protocol.Err("RESULT_TOO_LARGE", "document response too large"))
	}
}

// Snapshot only the exact sources that survived normal catalog projection.
// A consumer can further restrict this view. The client never supplies a route.
func (s *Server) docSourcesLocked(instances []map[string]any, scope []appdocs.Scope, mcp map[string]mcpBinding) []docsSource {
	allowed := map[string]appdocs.Scope{}
	for _, x := range scope {
		allowed[x.Instance] = x
	}
	type key struct{ id, name string }
	bindings := map[key]mcpBinding{}
	for _, b := range mcp {
		bindings[key{b.ref, b.member.Name}] = b
	}
	var out []docsSource
	for _, row := range instances {
		id, _ := row["id"].(string)
		names, ok := allowed[id]
		if scope != nil && !ok {
			continue
		}
		actions, _ := row["actions"].([]map[string]any)
		groups := map[[2]string]int{}
		for _, a := range actions {
			src, ok := a["source"].(Source)
			if !ok {
				continue
			}
			name, _ := a["name"].(string)
			if names.Visible != nil && !slices.Contains(names.Visible, name) {
				continue
			}
			b, matched := bindings[key{id, name}]
			if mcp != nil && (!matched || b.member.Source != src) {
				continue
			}
			k := [2]string{src.Channel, src.App}
			index, seen := groups[k]
			if !seen {
				info := s.sourceAppLocked(src)
				code := info.Package
				if code == "" {
					code = src.App
				}
				index = len(out)
				groups[k] = index
				out = append(out, docsSource{app: code, target: id, documentation: info.Documentation, staticOnly: names.StaticOnly})
			}
			d := &out[index]
			description, _ := a["description"].(string)
			schema, _ := a["inputSchema"].(map[string]any)
			member := BoundAction{Name: name, Description: description, Source: src, InputSchema: schema}
			d.members = append(d.members, member)
			if !d.staticOnly && d.documentation != nil && d.documentation.Action != "" && src.Action == d.documentation.Action && (scope == nil || slices.Contains(names.Actions, name)) && s.availableLocked(src) {
				if mcp == nil {
					rev := s.state.Published[id].Revision
					if pub, ok := s.state.WorkspacePublications[id]; ok {
						rev = pub.Revision
					}
					b = mcpBinding{ref: id, member: member, revision: rev}
				}
				d.provider = &b
			}
		}
	}
	return out
}

func (s *Server) adminDocsLocked() []docsSource {
	var out []docsSource
	for _, ch := range keys(s.snapshots) {
		for _, app := range s.snapshots[ch].Apps {
			code := app.Package
			if code == "" {
				code = app.App
			}
			d := docsSource{app: code, target: ch + "/" + app.App, documentation: app.Documentation}
			for _, a := range app.Actions {
				m := BoundAction{Name: a.Name, Description: a.Description, InputSchema: a.InputSchema, Source: Source{Channel: ch, App: app.App, Action: a.Name}}
				d.members = append(d.members, m)
				if app.Documentation != nil && app.Documentation.Action == a.Name {
					d.provider = &mcpBinding{member: m}
				}
			}
			out = append(out, d)
		}
	}
	return out
}

func (d docsSource) entries(includeSchema bool) []appdocs.Entry {
	var out []appdocs.Entry
	names := map[string]string{}
	for _, m := range d.members {
		names[m.Source.Action] = m.Name
	}
	if docs := d.documentation; docs != nil {
		for _, doc := range docs.Documents {
			if (d.staticOnly && len(doc.Actions) > 0) || slices.ContainsFunc(doc.Actions, func(name string) bool { return names[name] == "" }) {
				continue
			}
			title := doc.Title
			summary := doc.Summary
			if summary == "" {
				summary = docs.Description
			}
			t := appdocs.Topic{App: d.app, Target: d.target, Doc: doc.ID, Title: title, Summary: summary, Keywords: append(slices.Clone(doc.Keywords), docs.Keywords...)}
			for _, action := range doc.Actions {
				t.Actions = append(t.Actions, names[action])
			}
			out = append(out, appdocs.NewEntry(t, doc.Text))
		}
		if d.provider != nil {
			title := docs.Title
			if title == "" {
				title = d.app + " 使用说明"
			}
			t := appdocs.Topic{App: d.app, Target: d.target, Doc: "docs", Action: d.provider.member.Name, Title: title, Summary: docs.Description, Keywords: docs.Keywords}
			out = append(out, appdocs.NewEntry(t, docs.Description))
		}
	}
	// Even an app without a guide remains discoverable by its authorized
	// descriptions. Do not serialize input schemas on the catalog hot path.
	if includeSchema && !d.staticOnly && len(d.members) > 0 {
		var body strings.Builder
		for _, m := range d.members {
			schema, _ := json.Marshal(m.InputSchema)
			body.WriteString("## " + m.Name + "\n" + m.Description + "\n" + string(schema) + "\n")
		}
		out = append(out, appdocs.NewEntry(appdocs.Topic{App: d.app, Target: d.target, Doc: "_actions", Title: d.app + " · Action 接口", Summary: "当前可见操作和输入参数"}, body.String()))
	}
	return out
}

func documentationTopics(sources []docsSource) map[string]any {
	topics := make([]appdocs.Topic, 0)
	for _, e := range appdocs.Builtin() {
		topics = append(topics, e.Topic)
	}
	info := map[string]any{"version": 1, "tool": "oi_docs"}
	budget := 32 << 10
	for _, d := range sources {
		for _, e := range d.entries(false) {
			raw, _ := json.Marshal(e.Topic)
			if len(raw) > budget {
				info["truncated"] = true
				continue
			}
			budget -= len(raw)
			topics = append(topics, e.Topic)
		}
	}
	info["topics"] = topics
	return info
}

func (s *Server) queryDocs(ctx context.Context, r *http.Request, q docsRequest, admin bool, mcp map[string]mcpBinding) (string, outcome) {
	if err := q.Check(); err != nil {
		return "", outcome{err: err}
	}
	bearer := token(r)
	var sources []docsSource
	s.mu.Lock()
	if admin {
		sources = s.adminDocsLocked()
	} else {
		_, rows, problem := s.consumerDirectoryLocked(r, bearer)
		if problem != nil {
			s.mu.Unlock()
			return "", outcome{err: problem}
		}
		sources = s.docSourcesLocked(rows, q.Scope, mcp)
	}
	instance := s.state.InstanceID
	s.mu.Unlock()

	platform := appdocs.Builtin()
	var guides, schemas []appdocs.Entry
	var providers []*mcpBinding
	static := false
	for _, source := range sources {
		if q.App == "oi" && q.Target == "" {
			break // The platform namespace is unambiguous even with an instance named oi.
		}
		if q.App != "" && source.app != q.App || q.Target != "" && source.target != q.Target {
			continue
		}
		for _, e := range source.entries(true) {
			if e.Doc == "_actions" {
				schemas = append(schemas, e)
			} else {
				guides = append(guides, e)
			}
			if e.Doc == q.Doc && e.Action == "" {
				static = true
			}
		}
		if source.provider != nil {
			providers = append(providers, source.provider)
		}
	}
	// Free-text and directory searches never dispatch to workers. A provider
	// requires an explicitly selected application, instance and document.
	if !admin && !static && q.Doc != "" && q.Doc != "_actions" && q.App != "" && q.Target != "" && len(providers) > 0 {
		if len(providers) > 1 {
			return "", outcome{err: protocol.Err("AMBIGUOUS_DOCUMENT", "multiple providers match this application")}
		}
		b := providers[0]
		app := q.App
		q.App, q.Target, q.Scope = "", "", nil
		if q.Doc == "docs" {
			q.Doc = ""
		}
		raw, _ := json.Marshal(q)
		var params map[string]any
		json.Unmarshal(raw, &params)
		id, res := s.invoke(ctx, b.ref, b.member.Name, params, bearer, r.TLS != nil, b.identity, &b.member.Source, "", b.revision)
		if res.err == nil {
			res = providerPage(res.result, b, app, q.Doc)
		}
		return id, res
	}
	// Leave room for actual App guides on the first directory page. Never
	// bury them under every platform chapter and generated action schema.
	entries := slices.Concat(platform[:1], guides, platform[1:], schemas)
	page, err := appdocs.Search(entries, q, secretDigest(instance+"\x00"+bearer))
	if err != nil {
		return "", outcome{err: err}
	}
	raw, _ := json.Marshal(page)
	return "", outcome{result: raw}
}

// OIS, not an external document, supplies the identity of a result.
// Providers may return a page or a single text-bearing document.
func providerPage(raw json.RawMessage, b *mcpBinding, app, doc string) outcome {
	var page struct {
		Items   []map[string]any `json:"items"`
		Text    string           `json:"text"`
		Cursor  string           `json:"cursor"`
		Version string           `json:"version"`
	}
	invalid := outcome{err: protocol.Err("EXECUTION_ERROR", "invalid docs provider result")}
	if len(raw) > 128<<10 || json.Unmarshal(raw, &page) != nil {
		return invalid
	}
	if page.Items == nil {
		if page.Text == "" {
			return invalid
		}
		var one map[string]any
		if json.Unmarshal(raw, &one) != nil {
			return invalid
		}
		page.Items = []map[string]any{one}
	}
	items := []map[string]any{}
	for _, row := range page.Items {
		item := map[string]any{"app": app, "target": b.ref, "doc": doc, "action": b.member.Name, "revision": page.Version}
		for _, name := range []string{"doc", "title", "summary", "text", "section", "file", "line", "next_offset", "sections"} {
			if v, ok := row[name]; ok {
				item[name] = v
			}
		}
		if _, ok := item["title"]; !ok {
			item["title"] = item["doc"]
		}
		items = append(items, item)
	}
	output := map[string]any{"items": items}
	if page.Cursor != "" {
		output["cursor"] = page.Cursor
	}
	data, _ := json.Marshal(output)
	return outcome{result: data}
}
