package conftext

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"
)

func newFuncs(t *testing.T, root string) *ConftextFunctions {
	t.Helper()
	m := &ConftextFunctions{Root: root}
	if err := m.Provision(caddy.Context{}); err != nil {
		t.Fatalf("provision: %v", err)
	}
	return m
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
}

func readFn(m *ConftextFunctions) func(string) (map[string]any, error) {
	return m.CustomTemplateFunctions()["conftextRead"].(func(string) (map[string]any, error))
}

func writeFn(m *ConftextFunctions) func(string, map[string]any) (bool, error) {
	return m.CustomTemplateFunctions()["conftextWrite"].(func(string, map[string]any) (bool, error))
}

func TestCftReadMissingFile(t *testing.T) {
	m := newFuncs(t, t.TempDir())
	doc, err := readFn(m)("nope.cft")
	if err != nil {
		t.Fatalf("missing file should not error: %v", err)
	}
	if len(doc) != 0 {
		t.Fatalf("missing file should be empty map, got %v", doc)
	}
}

func TestCftReadCacheAndClone(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a.cft"), "---\ntitle: Hi\n---\nbody\n")
	m := newFuncs(t, root)
	fn := readFn(m)

	doc1, _ := fn("a.cft")
	doc1["title"] = "mutated"
	doc2, _ := fn("a.cft")
	if doc2["title"] != "Hi" {
		t.Fatalf("clone isolation broken: %v", doc2["title"])
	}
}

func TestCftReadCacheExpiry(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "a.cft")
	write(t, p, "---\ntitle: One\n---\n")
	m := newFuncs(t, root)
	fn := readFn(m)

	d1, _ := fn("a.cft")
	if d1["title"] != "One" {
		t.Fatalf("want One, got %v", d1["title"])
	}
	// bump modtime into the future so the cache entry is stale
	write(t, p, "---\ntitle: Two\n---\n")
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(p, future, future); err != nil {
		t.Fatal(err)
	}
	d2, _ := fn("a.cft")
	if d2["title"] != "Two" {
		t.Fatalf("cache did not expire: %v", d2["title"])
	}
}

func TestCftWriteInvalidatesCache(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a.cft"), "---\ntitle: One\n---\n")
	m := newFuncs(t, root)
	read, wr := readFn(m), writeFn(m)

	if _, err := read("a.cft"); err != nil {
		t.Fatal(err)
	}
	if _, err := wr("a.cft", map[string]any{"title": "Two"}); err != nil {
		t.Fatal(err)
	}
	doc, _ := read("a.cft")
	if doc["title"] != "Two" {
		t.Fatalf("cache not invalidated: %v", doc["title"])
	}
}

func TestCftWriteConcurrent(t *testing.T) {
	root := t.TempDir()
	m := newFuncs(t, root)
	wr := writeFn(m)

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			_, _ = wr("shared.cft", map[string]any{"title": "v"})
		}(i)
	}
	wg.Wait()
	if _, err := os.Stat(filepath.Join(root, "shared.cft")); err != nil {
		t.Fatalf("concurrent writes lost file: %v", err)
	}
}

func TestResolveSandbox(t *testing.T) {
	root := t.TempDir()
	m := newFuncs(t, root)
	// filepath.Clean("/"+rel) treats rel as absolute, so "../x" is sandboxed
	// to "/x" (inside root) and does not escape.
	if _, err := m.resolve("../escape.cft"); err != nil {
		t.Fatalf("clean('/'+rel) sandboxes ../, should not error: %v", err)
	}
	if _, err := m.resolve("ok.cft"); err != nil {
		t.Fatalf("in-root path should resolve: %v", err)
	}
}

func TestCftSection(t *testing.T) {
	m := newFuncs(t, t.TempDir())
	fn := m.CustomTemplateFunctions()["conftextSection"].(func(string, ...string) map[string]any)
	sec := fn("hello", "note")
	if sec["type"] != "note" || sec["text"] != "hello" {
		t.Fatalf("bad section: %v", sec)
	}
	def := fn("plain")
	if def["type"] != "text" {
		t.Fatalf("default type should be text: %v", def["type"])
	}
	empty := fn("x", "")
	if empty["type"] != "text" {
		t.Fatalf("empty type should default to text: %v", empty["type"])
	}
}

func TestHandlerRenders(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "page", "index.cft"), "---\ntitle: Hello\n---\nWorld body\n")
	write(t, filepath.Join(root, "_entry.html"), "<h1>{{ .title }}</h1><p>{{ .main.text }}</p>")

	m := &Conftext{Path: "page/index.cft", Template: "_entry.html", Root: root}
	m.funcs = newFuncs(t, root)

	req := httptest.NewRequest(http.MethodGet, "/page/", nil)
	repl := caddy.NewReplacer()
	req = req.WithContext(context.WithValue(req.Context(), caddy.ReplacerCtxKey, repl))
	rr := httptest.NewRecorder()

	if err := m.ServeHTTP(rr, req, nil); err != nil {
		t.Fatalf("serve: %v", err)
	}
	body := rr.Body.String()
	if !strings.Contains(body, "<h1>Hello</h1>") || !strings.Contains(body, "World body") {
		t.Fatalf("bad render: %s", body)
	}
}

func TestHandlerMissingCft(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "_entry.html"), "x")
	m := &Conftext{Path: "missing/index.cft", Template: "_entry.html", Root: root}
	m.funcs = newFuncs(t, root)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(context.WithValue(req.Context(), caddy.ReplacerCtxKey, caddy.NewReplacer()))
	rr := httptest.NewRecorder()
	err := m.ServeHTTP(rr, req, nil)
	if err == nil {
		t.Fatal("missing .cft should error")
	}
}

func TestHandlerMissingTemplate(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "page", "index.cft"), "---\ntitle: Hi\n---\n")
	m := &Conftext{Path: "page/index.cft", Template: "nope.html", Root: root}
	m.funcs = newFuncs(t, root)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(context.WithValue(req.Context(), caddy.ReplacerCtxKey, caddy.NewReplacer()))
	rr := httptest.NewRecorder()
	err := m.ServeHTTP(rr, req, nil)
	if err == nil {
		t.Fatal("missing template should error")
	}
}

func TestHandlerReplacerPath(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "guides", "ozarks", "index.cft"), "---\ntitle: Ozarks\n---\n")
	write(t, filepath.Join(root, "_entry.html"), "{{ .title }}")
	m := &Conftext{Path: "{path}/index.cft", Template: "_entry.html", Root: root}
	m.funcs = newFuncs(t, root)

	req := httptest.NewRequest(http.MethodGet, "/guides/ozarks", nil)
	repl := caddy.NewReplacer()
	repl.Set("path", "/guides/ozarks")
	req = req.WithContext(context.WithValue(req.Context(), caddy.ReplacerCtxKey, repl))
	rr := httptest.NewRecorder()
	if err := m.ServeHTTP(rr, req, nil); err != nil {
		t.Fatalf("serve: %v", err)
	}
	if rr.Body.String() != "Ozarks" {
		t.Fatalf("replacer path not applied: %s", rr.Body.String())
	}
}

func TestHandlerDefaultTemplate(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "p", "index.cft"), "---\ntitle: D\n---\n")
	write(t, filepath.Join(root, "_entry.html"), "{{ .title }}")
	m := &Conftext{Path: "p/index.cft", Root: root}
	if err := m.Provision(caddy.Context{}); err != nil {
		t.Fatal(err)
	}
	if m.Template != "_entry.html" {
		t.Fatalf("default template not set: %q", m.Template)
	}
}

func TestUnmarshalCaddyfile(t *testing.T) {
	d := caddyfile.NewTestDispenser(`conftext {path}/index.cft {
		template _entry.html
		root /srv/www
	}`)
	var m Conftext
	if err := m.UnmarshalCaddyfile(d); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if m.Path != "{path}/index.cft" || m.Template != "_entry.html" || m.Root != "/srv/www" {
		t.Fatalf("bad parse: %+v", m)
	}
}

func TestUnmarshalCaddyfileErrors(t *testing.T) {
	// missing path arg
	d := caddyfile.NewTestDispenser(`conftext`)
	var m Conftext
	if err := m.UnmarshalCaddyfile(d); err == nil {
		t.Fatal("missing path should error")
	}
	// unknown subdirective
	d = caddyfile.NewTestDispenser(`conftext x {
		bogus y
	}`)
	if err := m.UnmarshalCaddyfile(d); err == nil {
		t.Fatal("unknown subdirective should error")
	}
}

func TestUnmarshalFunctionsCaddyfile(t *testing.T) {
	d := caddyfile.NewTestDispenser(`conftext {
		root /srv/www
	}`)
	var m ConftextFunctions
	if err := m.UnmarshalCaddyfile(d); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if m.Root != "/srv/www" {
		t.Fatalf("bad root: %q", m.Root)
	}
	// unknown subdirective
	d = caddyfile.NewTestDispenser(`conftext {
		bogus x
	}`)
	if err := m.UnmarshalCaddyfile(d); err == nil {
		t.Fatal("unknown subdirective should error")
	}
}

func TestProvisionDefaultsRoot(t *testing.T) {
	m := &ConftextFunctions{}
	if err := m.Provision(caddy.Context{}); err != nil {
		t.Fatal(err)
	}
	if m.Root != "." {
		t.Fatalf("default root should be '.', got %q", m.Root)
	}
}

func TestCloneMapNested(t *testing.T) {
	src := map[string]any{
		"title": "x",
		"meta":  map[string]any{"author": "a"},
		"list":  []any{"one", "two"},
		"strs":  []string{"a", "b"},
	}
	dst := cloneMap(src)
	dst["title"] = "y"
	dst["meta"].(map[string]any)["author"] = "b"
	dst["list"].([]any)[0] = "z"
	dst["strs"].([]string)[0] = "z"
	if src["title"] != "x" || src["meta"].(map[string]any)["author"] != "a" ||
		src["list"].([]any)[0] != "one" || src["strs"].([]string)[0] != "a" {
		t.Fatalf("clone not deep: %v", src)
	}
}
