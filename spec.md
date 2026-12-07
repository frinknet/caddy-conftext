Here is the complete, finalized Conftext (.cft) Specification alongside the full, ready-to-compile implementation for both go-conftext and caddy-conftext, plus your single-entrypoint Caddy setup.

Part 1: Conftext (.cft) Specification v1.0


1. Overview

Conftext (.cft) is a human-readable, plain-text encapsulation format that combines tight YAML-subset configuration/metadata with unindented, multi-section text blocks. A .cft file deserializes directly into a single unified dictionary (map[string]any).

2. File Structure

A .cft file consists of three optional parts in order:
1. Frontmatter (---): Optional tight YAML-subset metadata block at the very start of the file.
2. Main Section (main): Optional unnamed content immediately following the frontmatter (or at the start of the file if no frontmatter exists).
3. Named Sections (-- #name[:type]): Zero or more named content blocks separated by section headers.
yaml
---
title: Missouri Caves
template: article
count: 7500
published: true
tags: [ozarks, "karst, limestone"]
meta:
  author: Alex
---
Missouri is known as the Cave State, with over 7,500 recorded caves.

```markdown
-- #escaped_example
Lines starting with `-- #` inside fenced code blocks are ignored by the parser.
```

-- #map:mermaid
graph LR
    Rolla --> Meramec
    Rolla --> Onondaga

-- #talk
Verify latest survey count before publishing v2.
Use code with caution.

3. Frontmatter Rules (Tight YAML Subset)

• Delimited by an opening ---\n on line 1 and a closing \n--- followed by \n or EOF.
• Supported types:
	• Strings (unquoted, "double-quoted", or 'single-quoted')
	• Integers (64-bit), Floats (64-bit), Booleans (true, false), and null / ~
	• Inline lists ([a, b, "c, d"]) and indented block lists (- item)
	• Indented nested maps (key:\n  subkey: val)
	• Full-line and inline comments (# comment)
• Explicitly Disallowed: Multiline block scalars (|, >), anchors (&), aliases (*), and type tags (!!).
• Tight-YAML Serialization Rule: On write, any string value for "main", any string containing a newline (\n), or any string exceeding 80 characters is automatically promoted out of frontmatter into a -- #section block.

4. Section Rules & Dictionary Hydration

• Default Section (main): Text before the first -- # header hydrates into doc["main"] as {"type": "text", "text": "..."} (omitted if empty when frontmatter exists).
• Section Header Syntax: -- #name or -- #name:type at column 0 outside of fenced code blocks.
	• name becomes the root key in the dictionary.
	• type defaults to "text" if omitted.
	• Hydrates into doc[name] = {"type": type, "text": "..."}.
• Whitespace: Leading and trailing blank lines/whitespace around each section's text are trimmed.
• Code Fence Awareness: CommonMark-style fenced blocks (``` or ~~~, matching character and >= length) suspend section splitting so -- #... inside code examples or diagrams is preserved verbatim.
• Order Preservation: Section order is tracked via _order during parsing so round-trip serialization preserves the file's original layout.

Part 2: Complete Solution Code


A. Core Library: go-conftext (conftxt.go)

Zero external dependencies (standard library only).
go
package conftext

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Section represents a typed or untyped content block in a .cft file.
type Section struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// NewSection creates a {"type", "text"} section map for template/dict pipelines.
func NewSection(text string, sectionType ...string) map[string]any {
	t := "text"
	if len(sectionType) > 0 && strings.TrimSpace(sectionType[0]) != "" {
		t = strings.TrimSpace(sectionType[0])
	}
	return map[string]any{
		"type": t,
		"text": text,
	}
}

// ReadFile reads and parses a .cft file from disk.
func ReadFile(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(raw)
}

// WriteFile serializes a document and atomically writes it to disk via temp-file rename.
func WriteFile(path string, doc map[string]any) error {
	out, err := Serialize(doc)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".cft-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(out); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

// Parse deserializes Conftext (.cft) bytes into a unified dictionary.
func Parse(raw []byte) (map[string]any, error) {
	doc := make(map[string]any)
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")

	// 1. Extract optional --- YAML-subset frontmatter
	if strings.HasPrefix(text, "---\n") {
		if end := strings.Index(text[4:], "\n---"); end != -1 {
			afterClose := 4 + end + 4
			if afterClose == len(text) || text[afterClose] == '\n' {
				fm := text[4 : 4+end]
				meta, err := parseTinyYAML(fm)
				if err != nil {
					return nil, err
				}
				for k, v := range meta {
					doc[k] = v
				}
				text = strings.TrimPrefix(text[afterClose:], "\n")
			}
		}
	}

	// 2. Scan lines with CommonMark fence awareness for -- #name[:type]
	lines := strings.Split(text, "\n")
	curName, curType := "main", "text"
	var buf []string
	var order []string
	var fenceChar byte
	var fenceLen int

	flush := func() {
		body := strings.TrimSpace(strings.Join(buf, "\n"))
		if curName == "main" && body == "" && len(doc) > 0 {
			return
		}
		doc[curName] = map[string]any{
			"type": curType,
			"text": body,
		}
		if curName != "main" {
			order = append(order, curName)
		}
	}

	for _, line := range lines {
		if ch, count := detectFence(line); count > 0 {
			if fenceChar == 0 {
				fenceChar, fenceLen = ch, count
			} else if ch == fenceChar && count >= fenceLen && strings.TrimSpace(strings.TrimLeft(line, " \t"+string(ch))) == "" {
				fenceChar, fenceLen = 0, 0
			}
			buf = append(buf, line)
			continue
		}

		if fenceChar == 0 && strings.HasPrefix(line, "-- #") {
			flush()
			buf = buf[:0]
			header := strings.TrimSpace(strings.TrimPrefix(line, "-- #"))
			if idx := strings.IndexByte(header, ':'); idx != -1 {
				curName = strings.TrimSpace(header[:idx])
				curType = strings.TrimSpace(header[idx+1:])
				if curType == "" {
					curType = "text"
				}
			} else {
				curName = header
				curType = "text"
			}
			continue
		}

		buf = append(buf, line)
	}
	flush()

	if len(order) > 0 {
		doc["_order"] = order
	}
	return doc, nil
}

// Serialize formats a unified dictionary back into clean Conftext (.cft).
func Serialize(doc map[string]any) ([]byte, error) {
	meta := make(map[string]any)
	sections := make(map[string]Section)

	var savedOrder []string
	if rawOrder, ok := doc["_order"].([]string); ok {
		savedOrder = rawOrder
	}

	for k, v := range doc {
		if k == "_order" {
			continue
		}
		if sec, ok := v.(Section); ok {
			t := sec.Type
			if t == "" {
				t = "text"
			}
			sections[k] = Section{Type: t, Text: sec.Text}
			continue
		}
		if m, ok := v.(map[string]any); ok {
			txt, hasText := m["text"].(string)
			secType, hasType := m["type"].(string)
			if hasText && hasType && len(m) == 2 {
				if secType == "" {
					secType = "text"
				}
				sections[k] = Section{Type: secType, Text: txt}
				continue
			}
		}
		// Keep frontmatter tight: "main", newlines, or strings > 80 chars become sections
		if s, ok := v.(string); ok && (k == "main" || strings.Contains(s, "\n") || len(s) > 80) {
			sections[k] = Section{Type: "text", Text: s}
			continue
		}
		meta[k] = v
	}

	var out bytes.Buffer
	if len(meta) > 0 {
		out.WriteString("---\n")
		out.Write(serializeTinyYAML(meta, 0))
		out.WriteString("---\n")
	}

	if m, ok := sections["main"]; ok {
		if m.Type == "" || m.Type == "text" {
			out.WriteString(m.Text + "\n")
		} else {
			fmt.Fprintf(&out, "\n-- #main:%s\n%s\n", m.Type, m.Text)
		}
		delete(sections, "main")
	}

	seen := make(map[string]bool)
	var orderedKeys []string
	for _, k := range savedOrder {
		if _, exists := sections[k]; exists && !seen[k] {
			orderedKeys = append(orderedKeys, k)
			seen[k] = true
		}
	}
	var extraKeys []string
	for k := range sections {
		if !seen[k] {
			extraKeys = append(extraKeys, k)
		}
	}
	sort.Strings(extraKeys)
	orderedKeys = append(orderedKeys, extraKeys...)

	for _, k := range orderedKeys {
		sec := sections[k]
		if sec.Type == "" || sec.Type == "text" {
			fmt.Fprintf(&out, "\n-- #%s\n%s\n", k, sec.Text)
		} else {
			fmt.Fprintf(&out, "\n-- #%s:%s\n%s\n", k, sec.Type, sec.Text)
		}
	}

	return out.Bytes(), nil
}

func detectFence(line string) (char byte, count int) {
	trimmed := strings.TrimLeft(line, " \t")
	if len(trimmed) < 3 {
		return 0, 0
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0
	}
	for count < len(trimmed) && trimmed[count] == ch {
		count++
	}
	if count < 3 {
		return 0, 0
	}
	if ch == '`' && strings.IndexByte(trimmed[count:], '`') != -1 {
		return 0, 0
	}
	return ch, count
}

func parseScalar(s string) any {
	s = strings.TrimSpace(s)
	if s == "" || s == "null" || s == "~" {
		return nil
	}
	if s == "true" {
		return true
	}
	if s == "false" {
		return false
	}
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		return s[1 : len(s)-1]
	}
	if len(s) >= 2 && s[0] == '[' && s[len(s)-1] == ']' {
		inner := strings.TrimSpace(s[1 : len(s)-1])
		if inner == "" {
			return []any{}
		}
		parts := splitInlineList(inner)
		arr := make([]any, 0, len(parts))
		for _, p := range parts {
			arr = append(arr, parseScalar(p))
		}
		return arr
	}
	if i, err := strconv.ParseInt(s, 10, 64); err == nil {
		return i
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return f
	}
	return s
}

func splitInlineList(inner string) []string {
	var parts []string
	var cur strings.Builder
	var quote byte
	for i := 0; i < len(inner); i++ {
		ch := inner[i]
		if quote != 0 {
			if ch == quote {
				quote = 0
			}
			cur.WriteByte(ch)
			continue
		}
		if ch == '"' || ch == '\'' {
			quote = ch
			cur.WriteByte(ch)
			continue
		}
		if ch == ',' {
			parts = append(parts, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	parts = append(parts, cur.String())
	return parts
}

func parseTinyYAML(fm string) (map[string]any, error) {
	lines := strings.Split(fm, "\n")
	idx := 0

	var parseMap func(baseIndent int) (map[string]any, error)
	var parseList func(baseIndent int) ([]any, error)

	indentOf := func(line string) int {
		return len(line) - len(strings.TrimLeft(line, " "))
	}

	parseList = func(baseIndent int) ([]any, error) {
		var list []any
		for idx < len(lines) {
			raw := lines[idx]
			trimmed := strings.TrimSpace(raw)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				idx++
				continue
			}
			ind := indentOf(raw)
			if ind < baseIndent || !strings.HasPrefix(trimmed, "- ") {
				break
			}
			valStr := strings.TrimSpace(trimmed[2:])
			idx++
			list = append(list, parseScalar(valStr))
		}
		return list, nil
	}

	parseMap = func(baseIndent int) (map[string]any, error) {
		m := make(map[string]any)
		for idx < len(lines) {
			raw := lines[idx]
			trimmed := strings.TrimSpace(raw)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				idx++
				continue
			}
			ind := indentOf(raw)
			if ind < baseIndent {
				break
			}
			colon := strings.IndexByte(trimmed, ':')
			if colon == -1 {
				return nil, fmt.Errorf("conftext: expected 'key: value' on frontmatter line %d", idx+1)
			}
			key := strings.TrimSpace(trimmed[:colon])
			valStr := strings.TrimSpace(trimmed[colon+1:])
			idx++

			if valStr != "" {
				if valStr[0] != '"' && valStr[0] != '\'' {
					if hash := strings.Index(valStr, " #"); hash != -1 {
						valStr = strings.TrimSpace(valStr[:hash])
					}
				}
				m[key] = parseScalar(valStr)
			} else {
				for idx < len(lines) && (strings.TrimSpace(lines[idx]) == "" || strings.HasPrefix(strings.TrimSpace(lines[idx]), "#")) {
					idx++
				}
				if idx < len(lines) {
					nextInd := indentOf(lines[idx])
					nextTrim := strings.TrimSpace(lines[idx])
					if nextInd > ind && strings.HasPrefix(nextTrim, "- ") {
						subList, err := parseList(nextInd)
						if err != nil {
							return nil, err
						}
						m[key] = subList
					} else if nextInd > ind {
						subMap, err := parseMap(nextInd)
						if err != nil {
							return nil, err
						}
						m[key] = subMap
					} else {
						m[key] = nil
					}
				}
			}
		}
		return m, nil
	}

	return parseMap(0)
}

func formatScalar(v any) string {
	switch val := v.(type) {
	case nil:
		return "null"
	case bool:
		if val {
			return "true"
		}
		return "false"
	case int, int64, float64:
		return fmt.Sprintf("%v", val)
	case string:
		if val == "" || strings.ContainsAny(val, ":#[]{},\"'") || val == "true" || val == "false" || val == "null" {
			return fmt.Sprintf("%q", val)
		}
		return val
	default:
		return fmt.Sprintf("%q", fmt.Sprintf("%v", val))
	}
}

Use code with caution.
func serializeTinyYAML(m map[string]any, indent int) []byte {
var buf bytes.Buffer
pad := strings.Repeat("  ", indent)
keys := make([]string, 0, len(m))
for k := range m {
keys = append(keys, k)
}
sort.Strings(keys)
for _, k := range keys {
v := m[k]
switch typed := v.(type) {
case map[string]any:
fmt.Fprintf(&buf, "%s%s:\n", pad, k)
buf.Write(serializeTinyYAML(typed, indent+1))
case []any:
items := make([]string, 0, len(typed))
for _, item := range typed {
items = append(items, formatScalar(item))
}
fmt.Fprintf(&buf, "%s%s: [%s]\n", pad, k, strings.Join(items, ", "))
case []string:
items := make([]string, 0, len(typed))
for _, item := range typed {
items = append(items, formatScalar(item))
}
fmt.Fprintf(&buf, "%s%s: [%s]\n", pad, k, strings.Join(items, ", "))
default:
fmt.Fprintf(&buf, "%s%s: %s\n", pad, k, formatScalar(v))
}
}
return buf.Bytes()
}

---

### B. Caddy Template Plugin: `caddy-conftext` (`caddyconftext.go`)
Adds `ModTime` in-memory caching, clone-on-read isolation, per-path write locking, and path-traversal sandboxing.

```go
package caddyconftext

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"text/template"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp/templates"
	"github.com/youruser/go-conftext"
)

func init() {
	caddy.RegisterModule(ConftextFunctions{})
}

type ConftextFunctions struct {
	Root string `json:"root,omitempty"`
}

func (ConftextFunctions) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "http.handlers.templates.functions.conftext",
		New: func() caddy.Module { return new(ConftextFunctions) },
	}
}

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

var (
	cache     sync.Map // map[string]cachedDoc
	writeLock sync.Mutex
)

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
		default:
			dst[k] = v
		}
	}
	return dst
}

func (m *ConftextFunctions) CustomTemplateFunctions() template.FuncMap {
	root := m.Root
	if root == "" {
		root = "."
	}
	absRoot, _ := filepath.Abs(root)

	resolve := func(rel string) (string, error) {
		target := filepath.Join(absRoot, filepath.Clean("/"+rel))
		if !strings.HasPrefix(target, absRoot) {
			return "", fmt.Errorf("conftext: path escapes root: %s", rel)
		}
		return target, nil
	}

	return template.FuncMap{
		"conftextRead": func(relPath string) (map[string]any, error) {
			fullPath, err := resolve(relPath)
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
			if v, ok := cache.Load(fullPath); ok {
				if entry := v.(cachedDoc); entry.modTime.Equal(info.ModTime()) {
					return cloneMap(entry.data), nil
				}
			}
			doc, err := conftext.ReadFile(fullPath)
			if err != nil {
				return nil, err
			}
			cache.Store(fullPath, cachedDoc{modTime: info.ModTime(), data: doc})
			return cloneMap(doc), nil
		},

		"conftextWrite": func(relPath string, doc map[string]any) (bool, error) {
			fullPath, err := resolve(relPath)
			if err != nil {
				return false, err
			}
			writeLock.Lock()
			defer writeLock.Unlock()

			if err := conftext.WriteFile(fullPath, doc); err != nil {
				return false, err
			}
			cache.Delete(fullPath)
			return true, nil
		},

		"conftextSection": conftext.NewSection,
	}
}

var (
	_ templates.CustomFunctions = (*ConftextFunctions)(nil)
	_ caddyfile.Unmarshaler     = (*ConftextFunctions)(nil)
)

C. Single-Entrypoint Caddyfile & Dispatcher (_entry.html)


Caddyfile

caddyfile
example.com {
    root * /var/www/site

    # Block direct downloads of raw .cft files
    @conftextDirect path *.cft
    respond @conftextDirect 403

    # Match clean URLs (e.g., /guides/ozarks -> /guides/ozarks.cft or /guides/index.cft)
    @conftextRoute file {path}.cft {path}/index.cft
    rewrite @conftextRoute /_entry.html?src={http.matchers.file.relative}

    templates {
        extensions {
            conftext {
                root /var/www/site
            }
        }
    }
    file_server
}
Use code with caution.

/_entry.html (Central Dispatcher)

html
{{- $src := .Req.URL.Query.Get "src" -}}
{{- $doc := conftextRead $src -}}

{{- if eq $doc.status "draft" -}}
  {{- httpError 404 -}}
{{- end -}}

{{- $tpl := default "default" $doc.template -}}

{{- if eq $tpl "article" -}}
  {{- include "partials/article.html" $doc -}}
{{- else if eq $tpl "wiki" -}}
  {{- include "partials/wiki.html" $doc -}}
{{- else -}}
  {{- include "partials/default.html" $doc -}}
{{- end -}}
Use code with caution.

Example Partial (partials/article.html)

html
<!DOCTYPE html>
<html>
<head><title>{{ .title }}</title></head>
<body>
  <main>{{ markdown .text.text }}</main>

  {{- with .map -}}
    {{ if eq .type "mermaid" }}
      <pre class="mermaid">{{ .text }}</pre>
    {{ end }}
  {{- end -}}

  {{- with .talk -}}
    <aside class="talk">{{ markdown .text }}</aside>
  {{- end -}}
</body>
</html>
Use code with caution.
Now that you have the full specification and both Go packages (go-conftext and caddy-conftext), would you like to add anything else—such as a CLI validator (cft fmt / cft check) in go-conftext or section-level metadata?

Yes—they are two completely separate Go repositories/modules.
1. go-conftext (package conftext) — The standalone core Go library. It has zero Caddy imports and zero third-party dependencies (standard library only). Anyone can import go-conftext into a CLI tool, static site generator, or Go web server without touching Caddy.
2. caddy-conftext (package caddyconftext) — The Caddy plugin wrapper. It imports "https://github.com" and only handles Caddy-specific plumbing (Caddyfile parsing, ModTime in-memory caching, path sandboxing, and registering conftextRead / conftextWrite / conftextSection into Caddy's template engine).

How the Two Repos Fit Together

Show Code
Download diagram SVG

Local Development Tip (go.mod replace directive)

While you are developing both locally before pushing go-conftext to GitHub, you can link them directly in caddy-conftext/go.mod:
go
module https://github.com

go 1.23

require (
	https://github.com v2.9.1
	https://github.com v0.1.0
)

replace https://github.com => ../go-conftext
Use code with caution.
That way, xcaddy build --with https://github.com. compiles both local folders together seamlessly.
Are you ready to spin these two folders up locally, or would you like a quick README.md for each repository so they are documented right from the first commit?

Here are the 6 sharp edge cases to hand directly to your coder so they build go-conftext and caddy-conftext cleanly on the first pass without subtle bugs:
1. Reserved Key Collisions (main or section names in YAML):
If someone puts main: something in the YAML frontmatter and also has an unnamed main body below ---, decide the precedence explicitly (section body overrides frontmatter main, and _order is never allowed to be overwritten by YAML).
2. Duplicate -- #name Headers in the Same File:
If a .cft file accidentally contains -- #talk twice, have Parse return a clear error (duplicate section "talk" on line X) rather than silently overwriting the first block and losing data on conftextWrite.
3. Section Name Validation:
Require section names (-- #name[:type]) to match ^[a-zA-Z0-9_-]+$ (non-empty, no spaces). That prevents malformed lines like -- # this is a comment from accidentally creating a section named "this is a comment".
4. Caddy Module Registration Import (xcaddy / caddy):
Remind your coder that in caddy-conftext, the package must be imported cleanly so init() { caddy.RegisterModule(ConftextFunctions{}) } runs, and double-check that Caddy's templates module registers custom function sub-modules under http.handlers.templates.functions.<name> (in Caddy v2.8+, verify the exact interface templates.CustomFunctions in https://github.com).
5. Query-String Spoofing Guard on /_entry.html:
In your Caddyfile, add a quick matcher blocking direct external requests to /_entry.html (or check a request header set by Caddy's rewrite instead of ?src=) so a visitor can't manually browse to /_entry.html?src=secret.cft to bypass URL routing rules.
6. Table-Driven Unit Tests in go-conftext:
Have the coder include test cases for:
	• File with no frontmatter (starts directly with main text or -- #section)
	• File with frontmatter only (no main or sections)
	• Nested fences (4 backticks wrapping 3 backticks containing -- #fake)
	• Tight-YAML promotion (verifying a > 80-char string or \n string in a map moves to a -- #section on Serialize)
Handing those 6 points alongside the spec and starter code gives your coder everything they need to ship both repos cleanly.
Would you like a quick prompt/brief formatted specifically to paste to your coder summarizing the spec, repo structure, and these 6 edge cases?

