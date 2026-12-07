// Package conftext registers the Caddy plugin surface for the Conftext (.cft)
// format: a `conftext` handler directive that loads a .cft file and renders it
// inline through a template, plus conftextRead / conftextWrite / conftextSection
// template functions backed by a ModTime-keyed cache, a per-path write lock, and
// a path sandbox under root.
//
// The .cft parser/serializer is the separate go-conftext library
// (github.com/frinknet/go-conftext), imported here as lib.
package conftext

import (
	"errors"
	"fmt"
	"io/fs"
	"math/rand"
	"net/http"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"text/template"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp/templates"
	lib "github.com/frinknet/go-conftext"
)

func init() {
	caddy.RegisterModule(&Conftext{})
	caddy.RegisterModule(&ConftextFunctions{})
	httpcaddyfile.RegisterHandlerDirective("conftext", parseCaddyfileHandler)
	httpcaddyfile.RegisterDirectiveOrder("conftext", "before", "file_server")
}

// parseCaddyfileHandler is the httpcaddyfile handler parser for `conftext`.
func parseCaddyfileHandler(h httpcaddyfile.Helper) (caddyhttp.MiddlewareHandler, error) {
	var m Conftext
	err := m.UnmarshalCaddyfile(h.Dispenser)
	return &m, err
}

// Conftext is the handler directive: it loads the .cft at a literal path and
// renders it inline through a template.
type Conftext struct {
	// Path is the literal .cft path to load (e.g. {path}/index.cft).
	Path string `json:"path,omitempty"`
	// Template names the render template, relative to root.
	Template string `json:"template,omitempty"`
	// Root is the sandbox root; defaults to the templates FileRoot or ".".
	Root string `json:"root,omitempty"`

	funcs *ConftextFunctions

	tplMu   sync.RWMutex
	tpl     *template.Template
	tplName string
	tplMod  time.Time
}

func (*Conftext) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "http.handlers.conftext",
		New: func() caddy.Module { return new(Conftext) },
	}
}

func (m *Conftext) Provision(ctx caddy.Context) error {
	m.funcs = &ConftextFunctions{Root: m.Root}
	if err := m.funcs.Provision(ctx); err != nil {
		return err
	}
	if m.Template == "" {
		m.Template = "_entry.html"
	}
	return nil
}

func (m *Conftext) ServeHTTP(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler) error {
	repl := r.Context().Value(caddy.ReplacerCtxKey).(*caddy.Replacer)
	path := repl.ReplaceAll(m.Path, "")

	_, fullPath, err := m.funcs.resolve(path)
	if err != nil {
		return caddyhttp.Error(http.StatusForbidden, err)
	}
	info, err := fs.Stat(m.funcs.fsys, fullPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return caddyhttp.Error(http.StatusNotFound, err)
		}
		return caddyhttp.Error(http.StatusInternalServerError, err)
	}
	// The handler only reads the document, so it takes the cached value
	// without the clone the template funcs need for isolation.
	doc, err := m.funcs.cachedShared(fullPath, info.ModTime())
	if err != nil {
		return caddyhttp.Error(http.StatusInternalServerError, err)
	}

	tplName := repl.ReplaceAll(m.Template, "_entry.html")
	tpl, err := m.template(tplName)
	if err != nil {
		return caddyhttp.Error(http.StatusInternalServerError, err)
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := tpl.Execute(w, doc); err != nil {
		return caddyhttp.Error(http.StatusInternalServerError, err)
	}
	return nil
}

// template returns the parsed render template, reusing the cached one while the
// file's ModTime is unchanged. text/template is safe for concurrent Execute
// once parsed, so the cached value is shared across requests.
func (m *Conftext) template(tplName string) (*template.Template, error) {
	_, tplPath, err := m.funcs.resolve(tplName)
	if err != nil {
		return nil, err
	}
	info, err := fs.Stat(m.funcs.fsys, tplPath)
	if err != nil {
		return nil, err
	}

	m.tplMu.RLock()
	hit := m.tpl != nil && m.tplName == tplName && m.tplMod.Equal(info.ModTime())
	cached := m.tpl
	m.tplMu.RUnlock()
	if hit {
		return cached, nil
	}

	raw, err := fs.ReadFile(m.funcs.fsys, tplPath)
	if err != nil {
		return nil, err
	}
	tpl, err := template.New(tplName).
		Option("missingkey=zero").
		Funcs(m.funcs.CustomTemplateFunctions()).
		Parse(string(raw))
	if err != nil {
		return nil, err
	}

	m.tplMu.Lock()
	m.tpl, m.tplName, m.tplMod = tpl, tplName, info.ModTime()
	m.tplMu.Unlock()
	return tpl, nil
}

// UnmarshalCaddyfile parses `conftext <path> { template <file> [root <dir>] }`.
func (m *Conftext) UnmarshalCaddyfile(d *caddyfile.Dispenser) error {
	for d.Next() {
		if !d.Args(&m.Path) {
			return d.ArgErr()
		}
		for d.NextBlock(0) {
			switch d.Val() {
			case "template":
				if !d.Args(&m.Template) {
					return d.ArgErr()
				}
			case "root":
				if !d.Args(&m.Root) {
					return d.ArgErr()
				}
			default:
				return d.Errf("unrecognized subdirective: %s", d.Val())
			}
		}
	}
	return nil
}

// ConftextFunctions registers conftextRead / conftextWrite / conftextSection into the
// templates module.
type ConftextFunctions struct {
	// Root is the sandbox root, either a local path or "<fsname>:path" to use
	// a named Caddy filesystem. Unprefixed paths use the default (local) fs.
	Root string `json:"root,omitempty"`

	fsys     fs.FS
	basePath string
	fsName   string
	funcs    template.FuncMap

	mu    sync.Mutex
	cache sync.Map // map[string]cachedDoc, docs and listings keyed by path
}

func (*ConftextFunctions) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "http.handlers.templates.functions.conftext",
		New: func() caddy.Module { return new(ConftextFunctions) },
	}
}

func (m *ConftextFunctions) Provision(ctx caddy.Context) error {
	if m.Root == "" {
		m.Root = "."
	}
	m.fsName, m.basePath = splitFS(m.Root)
	if m.fsName == "" {
		// the default (local) filesystem: keep an absolute OS path so cache
		// keys and sandbox checks line up with the on-disk layout.
		abs, err := filepath.Abs(m.basePath)
		if err != nil {
			return err
		}
		m.basePath = abs
	}
	fsys, ok := ctx.FileSystems().Get(m.fsName)
	if !ok {
		return fmt.Errorf("conftext: filesystem %q not registered", m.fsName)
	}
	m.fsys = fsys
	m.funcs = m.buildFuncs()
	return nil
}

// UnmarshalCaddyfile parses `conftext { root <dir> }` for the functions module.
func (m *ConftextFunctions) UnmarshalCaddyfile(d *caddyfile.Dispenser) error {
	for d.Next() {
		for d.NextBlock(0) {
			switch d.Val() {
			case "root":
				if !d.Args(&m.Root) {
					return d.ArgErr()
				}
			default:
				return d.Errf("unrecognized subdirective: %s", d.Val())
			}
		}
	}
	return nil
}

type cachedDoc struct {
	modTime time.Time
	data    map[string]any
}

func cloneMap(src map[string]any) map[string]any {
	dst := make(map[string]any, len(src))
	for k, v := range src {
		switch typed := v.(type) {
		case map[string]any:
			dst[k] = cloneMap(typed)
		case []string:
			cp := make([]string, len(typed))
			copy(cp, typed)
			dst[k] = cp
		case []any:
			cp := make([]any, len(typed))
			copy(cp, typed)
			dst[k] = cp
		default:
			dst[k] = v
		}
	}
	return dst
}

// splitFS splits "<fsname>:path" into the filesystem name and the path within
// it. The split happens on the first colon. A missing or empty name means the
// default (local) filesystem; a path with no colon is treated as local.
func splitFS(p string) (string, string) {
	if i := strings.Index(p, ":"); i >= 0 {
		return p[:i], p[i+1:]
	}
	return "", p
}

// resolve returns the filesystem and the path within it for rel, sandboxed so
// it cannot escape basePath. Paths use "/" separators (the io/fs convention).
func (m *ConftextFunctions) resolve(rel string) (fs.FS, string, error) {
	target := path.Join(m.basePath, path.Clean("/"+rel))
	if target != m.basePath && !strings.HasPrefix(target, m.basePath+"/") {
		return nil, "", fmt.Errorf("conftext: path escapes root: %s", rel)
	}
	return m.fsys, target, nil
}

// cachedShared returns the parsed document at fullPath without cloning it,
// reusing the ModTime-keyed cache when the file is unchanged. The returned map
// is shared with the cache, so callers must treat it as read-only.
func (m *ConftextFunctions) cachedShared(fullPath string, modTime time.Time) (map[string]any, error) {
	if v, ok := m.cache.Load(fullPath); ok {
		if entry, isDoc := v.(cachedDoc); isDoc && entry.modTime.Equal(modTime) {
			return entry.data, nil
		}
	}
	raw, err := fs.ReadFile(m.fsys, fullPath)
	if err != nil {
		return nil, err
	}
	doc, err := lib.Parse(raw)
	if err != nil {
		return nil, err
	}
	m.cache.Store(fullPath, cachedDoc{modTime: modTime, data: doc})
	return doc, nil
}

// readCached returns a clone of the parsed document at fullPath, reusing the
// ModTime-keyed cache when the file is unchanged.
func (m *ConftextFunctions) readCached(fullPath string, modTime time.Time) (map[string]any, error) {
	doc, err := m.cachedShared(fullPath, modTime)
	if err != nil {
		return nil, err
	}
	return cloneMap(doc), nil
}

// listEntry is the cached state of one directory: the name set, each file's
// ModTime, and when that file is next due for a re-stat.
type listEntry struct {
	dirMod   time.Time
	names    []string
	modTimes map[string]time.Time
	expires  map[string]time.Time
}

// listRefreshMin and listRefreshMax bound the per-file re-stat delay. Each file
// draws its own value in this window, so refreshes spread out instead of
// arriving as one sweep that would show up as a latency spike.
const (
	listRefreshMin = 50 * time.Second
	listRefreshMax = 60 * time.Second
)

func nextRefresh() time.Time {
	spread := listRefreshMax - listRefreshMin
	return time.Now().Add(listRefreshMin + time.Duration(rand.Int63n(int64(spread))))
}

// listDir returns the parsed documents directly in fullDir whose names end in
// suffix, keyed by name with the suffix stripped.
//
// One Stat on the directory catches added, removed or renamed entries. Each
// file is re-stated only when its own jittered refresh is due, so a warm call
// does no per-file syscalls and the work never arrives all at once. Documents
// resolve through the document cache, so a conftextWrite that deletes one
// file's entry is visible on the next call. The returned map is fresh, so the
// caller may mutate it; the documents inside it are shared with the cache and
// must be treated as read-only.
func (m *ConftextFunctions) listDir(fullDir, suffix string) map[string]any {
	info, err := fs.Stat(m.fsys, fullDir)
	if err != nil {
		return map[string]any{}
	}

	key := fullDir + "\x00" + suffix
	entry, _ := m.cache.Load(key)
	list, ok := entry.(*listEntry)
	if !ok || !list.dirMod.Equal(info.ModTime()) {
		list = &listEntry{
			dirMod:   info.ModTime(),
			modTimes: make(map[string]time.Time),
			expires:  make(map[string]time.Time),
		}
		entries, err := fs.ReadDir(m.fsys, fullDir)
		if err != nil {
			return map[string]any{}
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			if !strings.HasSuffix(name, suffix) {
				continue
			}
			list.names = append(list.names, strings.TrimSuffix(name, suffix))
		}
		sort.Strings(list.names)
	}

	now := time.Now()
	out := make(map[string]any, len(list.names))
	for _, name := range list.names {
		path := filepath.Join(fullDir, name+suffix)
		modTime, known := list.modTimes[name]
		if !known || now.After(list.expires[name]) {
			st, err := fs.Stat(m.fsys, path)
			if err != nil {
				continue
			}
			modTime = st.ModTime()
			list.modTimes[name] = modTime
			list.expires[name] = nextRefresh()
		}
		doc, err := m.cachedShared(path, modTime)
		if err != nil {
			continue
		}
		out[name] = doc
	}
	m.cache.Store(key, list)
	return out
}

// normalizeExt lowercases a listing extension and guarantees a leading dot, so
// "cft", ".cft", and ".CFT" all select the same files.
func normalizeExt(ext string) string {
	ext = strings.ToLower(strings.TrimSpace(ext))
	if ext == "" {
		return ".cft"
	}
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	return ext
}

// CustomTemplateFunctions returns the function map built at Provision time.
func (m *ConftextFunctions) CustomTemplateFunctions() template.FuncMap {
	if m.funcs == nil {
		m.funcs = m.buildFuncs()
	}
	return m.funcs
}

func (m *ConftextFunctions) buildFuncs() template.FuncMap {
	return template.FuncMap{
		"conftextParse": func(text string) (map[string]any, error) {
			doc, err := lib.Parse([]byte(text))
			if err != nil {
				return nil, err
			}
			return cloneMap(doc), nil
		},

		"conftextList": func(dir string, ext ...string) (map[string]any, error) {
			suffix := normalizeExt("")
			if len(ext) > 0 {
				suffix = normalizeExt(ext[0])
			}
			_, fullDir, err := m.resolve(dir)
			if err != nil {
				return nil, err
			}
			return m.listDir(fullDir, suffix), nil
		},

		"conftextRead": func(relPath string) (map[string]any, error) {
			_, fullPath, err := m.resolve(relPath)
			if err != nil {
				return nil, err
			}
			info, err := fs.Stat(m.fsys, fullPath)
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return map[string]any{}, nil
				}
				return nil, err
			}
			return m.readCached(fullPath, info.ModTime())
		},

		"conftextWrite": func(relPath string, doc map[string]any) (bool, error) {
			_, fullPath, err := m.resolve(relPath)
			if err != nil {
				return false, err
			}
			if m.fsName != "" {
				return false, fmt.Errorf("conftextWrite: writes are only supported on the local filesystem")
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			if err := lib.WriteFile(fullPath, doc); err != nil {
				return false, err
			}
			m.cache.Delete(fullPath)
			return true, nil
		},

		"conftextSection": lib.NewSection,
	}
}

var (
	_ templates.CustomFunctions = (*ConftextFunctions)(nil)
	_ caddyfile.Unmarshaler     = (*Conftext)(nil)
	_ caddyfile.Unmarshaler     = (*ConftextFunctions)(nil)
)
