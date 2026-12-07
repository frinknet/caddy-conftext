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

func parseFn(m *ConftextFunctions) func(string) (map[string]any, error) {
	return m.CustomTemplateFunctions()["conftextParse"].(func(string) (map[string]any, error))
}

func listFn(m *ConftextFunctions) func(string, ...string) (map[string]any, error) {
	return m.CustomTemplateFunctions()["conftextList"].(func(string, ...string) (map[string]any, error))
}

func TestCftParseString(t *testing.T) {
	m := newFuncs(t, t.TempDir())
	fn := parseFn(m)

	doc, err := fn("---\ntitle: Parsed\n---\nBody here\n")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if doc["title"] != "Parsed" {
		t.Fatalf("want Parsed, got %v", doc["title"])
	}
	sec, ok := doc["text"].(map[string]any)
	if !ok || sec["text"] != "Body here" {
		t.Fatalf("unnamed body should land in text: %v", doc["text"])
	}
}

func TestCftParseIsolated(t *testing.T) {
	m := newFuncs(t, t.TempDir())
	fn := parseFn(m)

	doc, _ := fn("---\ntitle: One\n---\n")
	doc["title"] = "mutated"
	again, _ := fn("---\ntitle: One\n---\n")
	if again["title"] != "One" {
		t.Fatalf("parse result not isolated: %v", again["title"])
	}
}

func TestCftParseInvalid(t *testing.T) {
	m := newFuncs(t, t.TempDir())
	if _, err := parseFn(m)("---\ntitle: x\nno colon here\n---\n"); err == nil {
		t.Fatal("malformed frontmatter should error")
	}
}

func TestCftListKeysAreStrippedNames(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "guides", "alpha.cft"), "---\ntitle: Alpha\n---\n")
	write(t, filepath.Join(root, "guides", "beta.cft"), "---\ntitle: Beta\n---\n")
	write(t, filepath.Join(root, "guides", "notes.txt"), "ignored")
	m := newFuncs(t, root)

	list, err := listFn(m)("guides")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("want 2 .cft entries, got %d: %v", len(list), list)
	}
	alpha, ok := list["alpha"].(map[string]any)
	if !ok {
		t.Fatalf("key should be extension-stripped name: %v", list)
	}
	if alpha["title"] != "Alpha" {
		t.Fatalf("bad doc under alpha: %v", alpha)
	}
	if _, exists := list["notes"]; exists {
		t.Fatalf("non-matching extension leaked in: %v", list)
	}
}

func TestCftListCustomExt(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "guides", "a.guides"), "---\ntitle: A\n---\n")
	write(t, filepath.Join(root, "guides", "b.cft"), "---\ntitle: B\n---\n")
	m := newFuncs(t, root)

	list, err := listFn(m)("guides", ".guides")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("want only .guides, got %v", list)
	}
	if _, ok := list["a"].(map[string]any); !ok {
		t.Fatalf("want key a: %v", list)
	}
}

func TestCftListMissingDir(t *testing.T) {
	m := newFuncs(t, t.TempDir())
	list, err := listFn(m)("nope")
	if err != nil {
		t.Fatalf("missing dir should not error: %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("missing dir should be empty map, got %v", list)
	}
}

func TestCftListSharedAndModTime(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "guides", "a.cft"), "---\ntitle: One\n---\n")
	m := newFuncs(t, root)
	fn := listFn(m)
	wr := m.CustomTemplateFunctions()["conftextWrite"].(func(string, map[string]any) (bool, error))

	first, _ := fn("guides")
	second, _ := fn("guides")
	if first["a"].(map[string]any)["title"] != "One" {
		t.Fatalf("want One, got %v", first["a"])
	}
	if second["a"].(map[string]any)["title"] != "One" {
		t.Fatalf("want One, got %v", second["a"])
	}
	// the name set is cached, so the listing is not re-read from disk
	if len(mustNames(t, m)) != 1 {
		t.Fatal("expected the directory name set to be cached")
	}

	// invalidating only the file is enough: the listing reflects the write
	if _, err := wr("guides/a.cft", map[string]any{"title": "Two"}); err != nil {
		t.Fatal(err)
	}
	third, _ := fn("guides")
	if got := third["a"].(map[string]any)["title"]; got != "Two" {
		t.Fatalf("listing did not reflect the write: %v", got)
	}

	// a directory ModTime change (add, remove or rename) rebuilds the name set
	write(t, filepath.Join(root, "guides", "b.cft"), "---\ntitle: Three\n---\n")
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(filepath.Join(root, "guides"), future, future); err != nil {
		t.Fatal(err)
	}
	fourth, _ := fn("guides")
	if len(fourth) != 2 {
		t.Fatalf("listing did not rebuild after an entry was added: %v", fourth)
	}
	if got := fourth["b"].(map[string]any)["title"]; got != "Three" {
		t.Fatalf("want Three, got %v", got)
	}
}

// mustNames returns the cached name set for the guides directory.
func mustNames(t *testing.T, m *ConftextFunctions) []string {
	t.Helper()
	v, ok := m.cache.Load(filepath.Join(mustAbs(t, m), "guides") + "\x00.cft")
	if !ok {
		t.Fatal("name set not cached")
	}
	list, ok := v.(*listEntry)
	if !ok {
		t.Fatalf("unexpected cache entry %T", v)
	}
	return list.names
}

func mustAbs(t *testing.T, m *ConftextFunctions) string {
	t.Helper()
	abs, err := filepath.Abs(m.Root)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

func TestCftListIgnoresNonMatchingAndDirs(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "guides", "a.cft"), "---\ntitle: A\n---\n")
	write(t, filepath.Join(root, "guides", "b.txt"), "skip")
	if err := os.MkdirAll(filepath.Join(root, "guides", "nested.cft"), 0o755); err != nil {
		t.Fatal(err)
	}
	m := newFuncs(t, root)

	list, _ := listFn(m)("guides")
	if len(list) != 1 {
		t.Fatalf("want only a.cft, got %v", list)
	}
	if _, ok := list["a"].(map[string]any); !ok {
		t.Fatalf("want key a: %v", list)
	}
}

func TestCftWriteInvalidatesList(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "guides", "a.cft"), "---\ntitle: One\n---\n")
	m := newFuncs(t, root)
	funcs := m.CustomTemplateFunctions()
	list := funcs["conftextList"].(func(string, ...string) (map[string]any, error))
	wr := funcs["conftextWrite"].(func(string, map[string]any) (bool, error))

	first, _ := list("guides")
	if got := first["a"].(map[string]any)["title"]; got != "One" {
		t.Fatalf("want One, got %v", got)
	}
	// conftextWrite renames a temp file over the target, which changes the
	// directory ModTime, so the listing rebuilds without explicit invalidation
	if _, err := wr("guides/a.cft", map[string]any{"title": "Two"}); err != nil {
		t.Fatal(err)
	}
	second, _ := list("guides")
	if got := second["a"].(map[string]any)["title"]; got != "Two" {
		t.Fatalf("write did not invalidate the listing: %v", got)
	}
}

func TestCftParseDoesNotCache(t *testing.T) {
	m := newFuncs(t, t.TempDir())
	fn := parseFn(m)

	if _, err := fn("---\ntitle: Parsed\n---\nbody\n"); err != nil {
		t.Fatal(err)
	}
	n := 0
	m.cache.Range(func(_, _ any) bool {
		n++
		return true
	})
	if n != 0 {
		t.Fatalf("conftextParse must not populate the cache, found %d entries", n)
	}
}

func TestNormalizeExt(t *testing.T) {
	cases := map[string]string{
		"":        ".cft",
		"cft":     ".cft",
		".cft":    ".cft",
		" .CFT ":  ".cft",
		".guides": ".guides",
	}
	for in, want := range cases {
		if got := normalizeExt(in); got != want {
			t.Fatalf("normalizeExt(%q) = %q, want %q", in, got, want)
		}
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
	if _, _, err := m.resolve("../escape.cft"); err != nil {
		t.Fatalf("clean('/'+rel) sandboxes ../, should not error: %v", err)
	}
	if _, _, err := m.resolve("ok.cft"); err != nil {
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
	write(t, filepath.Join(root, "_entry.html"), "<h1>{{ .title }}</h1><p>{{ .text.text }}</p>")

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

func TestHandlerRangesListAndParse(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "guides", "alpha.cft"), "---\ntitle: Alpha\n---\nbody a\n")
	write(t, filepath.Join(root, "guides", "beta.cft"), "---\ntitle: Beta\n---\nbody b\n")
	write(t, filepath.Join(root, "_entry.html"),
		`{{ range $filename, $conftext := conftextList "guides" ".cft" }}<i>{{ $filename }}={{ $conftext.title }}</i>{{ end }}`)

	m := &Conftext{Path: "guides/alpha.cft", Template: "_entry.html", Root: root}
	m.funcs = newFuncs(t, root)

	req := httptest.NewRequest(http.MethodGet, "/guides/", nil)
	req = req.WithContext(context.WithValue(req.Context(), caddy.ReplacerCtxKey, caddy.NewReplacer()))
	rr := httptest.NewRecorder()
	if err := m.ServeHTTP(rr, req, nil); err != nil {
		t.Fatalf("serve: %v", err)
	}
	want := "<i>alpha=Alpha</i><i>beta=Beta</i>"
	if rr.Body.String() != want {
		t.Fatalf("range over list wrong:\n got %q\nwant %q", rr.Body.String(), want)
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
		t.Fatalf("bad parse: path=%q template=%q root=%q", m.Path, m.Template, m.Root)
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

func TestSplitFS(t *testing.T) {
	cases := []struct {
		in, wantName, wantPath string
	}{
		{"", "", ""},
		{"guides", "", "guides"},
		{"./guides", "", "./guides"},
		{"mem:guides", "mem", "guides"},
		{"mem:/abs/guides", "mem", "/abs/guides"},
		{"a:b:c", "a", "b:c"},
	}
	for _, c := range cases {
		name, p := splitFS(c.in)
		if name != c.wantName || p != c.wantPath {
			t.Fatalf("splitFS(%q) = (%q, %q), want (%q, %q)", c.in, name, p, c.wantName, c.wantPath)
		}
	}
}

func TestConftextReadNamedFilesystem(t *testing.T) {
	memDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(memDir, "guides"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(memDir, "guides", "doc.cft"),
		[]byte("---\ntitle: Named\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := &ConftextFunctions{
		Root:     "mem:guides",
		fsName:   "mem",
		basePath: "guides",
		fsys:     os.DirFS(memDir),
	}
	fn := m.CustomTemplateFunctions()["conftextRead"].(func(string) (map[string]any, error))
	doc, err := fn("doc.cft")
	if err != nil {
		t.Fatalf("read from named filesystem: %v", err)
	}
	if doc["title"] != "Named" {
		t.Fatalf("want title Named from named filesystem, got %v", doc["title"])
	}
	// the same relative path on the local OS filesystem must not resolve it
	local := &ConftextFunctions{Root: t.TempDir()}
	if err := local.Provision(caddy.Context{}); err != nil {
		t.Fatal(err)
	}
	localFn := local.CustomTemplateFunctions()["conftextRead"].(func(string) (map[string]any, error))
	localDoc, err := localFn("doc.cft")
	if err != nil {
		t.Fatal(err)
	}
	if len(localDoc) != 0 {
		t.Fatal("local filesystem should not see the named filesystem's file")
	}
}
