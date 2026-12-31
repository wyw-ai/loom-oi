package appdocs

import (
	"strings"
	"testing"
)

func TestGuides(t *testing.T) {
	for q, doc := range map[string]string{
		"如何开发一个 OIApp": "app-development", "自定义工具": "app-development", "接收事件": "events", "添加使用说明": "documentation", "Registry 上架": "distribution",
	} {
		p, err := Search(Builtin(), Request{Query: q}, "alice")
		if err != nil || len(p.Items) == 0 || p.Items[0].Doc != doc || p.Items[0].Text == "" {
			t.Errorf("%q got %v %v", q, p, err)
		}
	}
}

func TestSearchReadAndPages(t *testing.T) {
	a := NewEntry(Topic{App: "units", Target: "alpha", Doc: "start", Title: "入门"}, "# 示例\n甲🐈相邻词😀乙\n```sh\n# 示例\n```\n## 下一节\n不应跨节")
	b := NewEntry(Topic{App: "units", Target: "beta", Doc: "start", Title: "入门"}, "不同的文档")
	rows := []Entry{a, b}
	q := Request{App: "units", Doc: "start"}
	if _, err := Search(rows, q, "a"); err == nil || err.Code != "AMBIGUOUS_DOCUMENT" {
		t.Fatal(err)
	}
	q.Target = "alpha"
	q.Section = "示例"
	size := 3
	section := ""
	for {
		p, err := Search(rows, q, "a")
		if err != nil || len(p.Items) != 1 {
			t.Fatal(err, p)
		}
		section += p.Items[0].Text
		if p.Cursor == "" {
			break
		}
		q.Cursor = p.Cursor
	}
	if !strings.Contains(section, "# 示例\n```") || strings.Contains(section, "不应跨节") {
		t.Fatal(section)
	}
	one := 1
	q = Request{Query: "相邻词", Before: &one, After: &one}
	p, err := Search(rows, q, "a")
	if err != nil || len(p.Items) != 1 || p.Items[0].Text != "🐈相邻词😀" || p.Items[0].Line != 2 {
		t.Fatal(err, p)
	}
	q = Request{Doc: "start", Target: "alpha", Length: &size}
	p, err = Search(rows, q, "a")
	if err != nil || p.Cursor == "" || p.Items[0].Text != "# 示" {
		t.Fatal(err, p)
	}
	q.Cursor = p.Cursor
	next, err := Search(rows, q, "a")
	if err != nil || next.Items[0].Text != "例\n甲" {
		t.Fatal(err, next)
	}
	if _, err = Search(rows, q, "b"); err == nil || err.Code != "STALE_CURSOR" {
		t.Fatal(err)
	}
	rows[0] = NewEntry(a.Topic, a.Body+"changed")
	if _, err = Search(rows, q, "a"); err == nil || err.Code != "STALE_CURSOR" {
		t.Fatal(err)
	}
	if _, err = Search(rows[1:], q, "a"); err == nil || err.Code != "STALE_CURSOR" {
		t.Fatal(err)
	}
}

func TestTopicPageVisibilityAndLimits(t *testing.T) {
	one, large, minus := 1, 4001, -1
	for _, q := range []Request{{Limit: &large}, {Offset: &minus, Doc: "a"}, {Section: "a"}, {Query: "term", Offset: &one, Doc: "a"}, {Doc: "a", Length: &large}, {Before: &minus}} {
		if _, err := Search(Builtin(), q, "a"); err == nil {
			t.Fatal(q)
		}
	}
	q := Request{Limit: &one}
	p, err := Search(Builtin(), q, "a")
	if err != nil || len(p.Items) != 1 || p.Items[0].Text != "" || p.Cursor == "" {
		t.Fatal(err, p)
	}
	q.Cursor = p.Cursor
	next, err := Search(Builtin(), q, "a")
	if err != nil || next.Items[0].Doc == p.Items[0].Doc {
		t.Fatal(err, next)
	}
	q.Query = "widget"
	if _, err = Search(Builtin(), q, "a"); err == nil || err.Code != "STALE_CURSOR" {
		t.Fatal(err)
	}
}
