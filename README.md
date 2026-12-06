# caddy-conftext

Caddy v2 plugin that exposes [Conftext](../go-conftext) (`.cft`) documents to
Caddy's `templates` module as `conftextRead`, `conftextWrite`, and
`conftextSection`.

The `.cft` parser/serializer is a separate, dependency-free library,
[`go-conftext`](../go-conftext) (package `conftext`). This repo is only the
Caddy plumbing: Caddyfile parsing, a `ModTime`-keyed cache, clone-on-read
isolation, a per-path write lock, and a path sandbox under `root`.

## Status

The plugin is implemented: `conftext` handler directive, `conftextRead` /
`conftextWrite` / `conftextSection` template funcs, ModTime cache, clone-on-read,
per-path write lock, and path sandbox. `BACKLOG.md` lists the remaining
e2e gaps.

## Layout

- Root `conftext.go` — blank-imports `pkg/conftext` so the modules register.
- `pkg/conftext/` — the handler directive and template funcs.
- `www/` — example site (`Caddyfile`, `_entry.html`, sample `.cft`).
- `test/` — unit and e2e harnesses.

## Template functions

Registered under `http.handlers.templates.functions.conftext` via
`templates.CustomFunctions`, configured by the global `conftext` option:

| Function      | Signature                          | Behavior                                                        |
| ------------- | ---------------------------------- | --------------------------------------------------------------- |
| `conftextRead`     | `(relPath string) (map[string]any, error)` | Parse a `.cft` under `root`; cached by `ModTime`; returns a clone. Missing file → empty map. |
| `conftextWrite`    | `(relPath string, doc map[string]any) (bool, error)` | Serialize under `root` under a per-path lock; invalidates the cache entry. |
| `conftextSection`  | `(text string, sectionType ...string) map[string]any` | Build a `{"type","text"}` section map.           |

`root` defaults to `.`; `relPath` is cleaned and sandboxed so it cannot
escape `root`.

## Caddyfile

`conftext <path>` is a handler directive: it loads the `.cft` at `<path>`
and renders it inline through the template funcs. The literal argument is
registered with `RegisterDirective` (not `RegisterHandlerDirective`) so it
is not mistaken for a path matcher.

```caddyfile
example.com {
	root * /srv/www

	@conftextDirect path *.cft
	respond @conftextDirect 403

	# /guides/ozarks -> /guides/ozarks/index.cft
	conftext {path}/index.cft {
		template _entry.html
	}

	file_server
}
```

The `template` subdirective names the template file (relative to `root`)
the loaded `.cft` is rendered into. The parsed document is the template's
`.` data, so `{{ .title }}`, `{{ .main.text }}`, and named sections like
`{{ with .talk }}{{ .text }}{{ end }}` are available directly.

The same template can also call the funcs directly — `conftextRead` to load
another `.cft`, `conftextWrite` to persist one, `conftextSection` to build a
`{type,text}` map. The `www/_entry.html` example shows both: it uses `.`
from the directive and calls `conftextRead`/`conftextSection` for a second file.

`www/` holds an example-only dispatcher (`_entry.html`, `partials/`, and a
sample `.cft`). It is sample content, not a shipped reference site.

## Local development

`go.mod` requires the published module:

```
require github.com/frinknet/go-conftext v0.1.0
```

To develop against a local checkout instead, add a temporary replace:

```
replace github.com/frinknet/go-conftext => ../go-conftext
```

Drop the replace before committing.

## Build and test

All Go tooling runs inside Docker; no host toolchain.

```sh
sh test/unit.sh          # gofmt -l . && go vet ./... && go test ./...
./build.sh               # builds <slug>:test from NOTICE
sh test/e2e.sh           # runs the image harness against that image
```

`build.sh`, `Dockerfile`, `NOTICE`, and `LICENSE` are operator-owned; report
needed changes instead of editing them.
