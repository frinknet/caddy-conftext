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
	"fmt"
	"net/http"
	"os"
	"path/filepath"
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
	caddy.RegisterModule(Conftext{})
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
}

func (Conftext) CaddyModule() caddy.ModuleInfo {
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

	fullPath, err := m.funcs.resolve(path)
	if err != nil {
		return caddyhttp.Error(http.StatusForbidden, err)
	}
	doc, err := lib.ReadFile(fullPath)
	if err != nil {
		if os.IsNotExist(err) {
			return caddyhttp.Error(http.StatusNotFound, err)
		}
		return caddyhttp.Error(http.StatusInternalServerError, err)
	}

	tplName := repl.ReplaceAll(m.Template, "_entry.html")
	tplPath, err := m.funcs.resolve(tplName)
	if err != nil {
		return caddyhttp.Error(http.StatusInternalServerError, err)
	}
	raw, err := os.ReadFile(tplPath)
	if err != nil {
		return caddyhttp.Error(http.StatusInternalServerError, err)
	}

	tpl := template.New(tplName).Option("missingkey=zero")
	tpl = tpl.Funcs(m.funcs.CustomTemplateFunctions())
	tpl, err = tpl.Parse(string(raw))
	if err != nil {
		return caddyhttp.Error(http.StatusInternalServerError, err)
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := tpl.Execute(w, doc); err != nil {
		return caddyhttp.Error(http.StatusInternalServerError, err)
	}
	return nil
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
	Root string `json:"root,omitempty"`

	mu    sync.Mutex
	cache sync.Map // map[string]cachedDoc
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

func (m *ConftextFunctions) resolve(rel string) (string, error) {
	absRoot, err := filepath.Abs(m.Root)
	if err != nil {
		return "", err
	}
	target := filepath.Join(absRoot, filepath.Clean("/"+rel))
	if target != absRoot && !strings.HasPrefix(target, absRoot+string(os.PathSeparator)) {
		return "", fmt.Errorf("conftext: path escapes root: %s", rel)
	}
	return target, nil
}

func (m *ConftextFunctions) CustomTemplateFunctions() template.FuncMap {
	return template.FuncMap{
		"conftextRead": func(relPath string) (map[string]any, error) {
			fullPath, err := m.resolve(relPath)
			if err != nil {
				return nil, err
			}
			info, err := os.Stat(fullPath)
			if err != nil {
				if os.IsNotExist(err) {
					return map[string]any{}, nil
				}
				return nil, err
			}
			if v, ok := m.cache.Load(fullPath); ok {
				if entry := v.(cachedDoc); entry.modTime.Equal(info.ModTime()) {
					return cloneMap(entry.data), nil
				}
			}
			doc, err := lib.ReadFile(fullPath)
			if err != nil {
				return nil, err
			}
			m.cache.Store(fullPath, cachedDoc{modTime: info.ModTime(), data: doc})
			return cloneMap(doc), nil
		},

		"conftextWrite": func(relPath string, doc map[string]any) (bool, error) {
			fullPath, err := m.resolve(relPath)
			if err != nil {
				return false, err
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
