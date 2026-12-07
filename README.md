# caddy-conftext

Caddy v2 plugin that exposes [Conftext](../go-conftext) (`.cft`) documents to
Caddy's `templates` module as `conftextRead`, `conftextWrite`,
`conftextSection`, `conftextParse`, and `conftextList`.

The `.cft` parser/serializer is a separate, dependency-free library,
[`go-conftext`](../go-conftext) (package `conftext`). This repo is only the
Caddy plumbing: Caddyfile parsing, a `ModTime`-keyed cache, clone-on-read
isolation, a per-path write lock, and a path sandbox under `root`.

## Status

The plugin is implemented: `conftext` handler directive, `conftextRead` /
`conftextWrite` / `conftextSection` / `conftextParse` / `conftextList` template
funcs, ModTime cache, clone-on-read, per-path write lock, and path sandbox.
`BACKLOG.md` lists the remaining e2e gaps.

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
| `conftextParse`    | `(text string) (map[string]any, error)` | Parse `.cft` text held in a string; no file, no cache. Malformed frontmatter → error. |
| `conftextList`     | `(dir string, ext ...string) (map[string]any, error)` | Parse every `*.cft` (or `ext`) file directly in `dir`; map keyed by filename with the extension stripped, each value a parsed doc. Cached by `ModTime`. Missing dir → empty map. |

`root` defaults to `.`; `relPath` and `dir` are cleaned and sandboxed so they
cannot escape `root`. `ext` defaults to `.cft` and accepts `cft` or `.cft`.

## Filesystems

Every path — `root`, the `conftext` handler's `path`/`template`, and the
template-function arguments — can be written as `<fsname>:path` to use a named
Caddy filesystem (`caddy.FileSystems`), or left unprefixed to use the default
(local) filesystem:

```text
# default (local) filesystem
conftext {path}/index.cft { root /srv/www }

# named filesystem (registered via JSON config)
conftext mem:{path}/index.cft
```

Unprefixed paths are never required to carry a `local:` prefix; no prefix is
the local filesystem. Reads go through Caddy's file system, so named (possibly
read-only) filesystems work for `conftextRead`, `conftextList`, and the
handler/template. `conftextWrite` writes through the local OS filesystem only,
since Caddy's `fs.FS` abstraction is read-only; writing to a named non-local
filesystem returns an error.
Listing is flat, not recursive, and files are visited in name order.

```text
{{ range $filename, $doc := conftextList "guides" ".cft" }}
  <h2>{{ $filename }}</h2>
  <p>{{ $doc.title }}</p>
{{ end }}
```

`range` over a map needs `$`-prefixed variables, so `conftextList` is consumed
as `{{ range $filename, $doc := ... }}`, not `{{ range filename, doc := ... }}`.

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
`.` data, so `{{ .title }}`, `{{ .text.text }}`, and named sections like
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
require github.com/frinknet/go-conftext v1.0.4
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
sh test/load.sh          # load test: one doc + a directory listing
```

`test/load.sh` starts `<slug>:test` with a generated Caddyfile and docroot and
drives it from a stdlib-only Go generator in the builder container. It reports
mean and p50/p90/p95/p99 latency plus median throughput across trials, and gates
on `TARGET_RPS` (default 20000) for the single-document route. `WORKERS`
(default 50), `DURATION` (default 5), `LOAD_TRIALS` (default 3), `LOAD_DOCS`
(default 64), and `GATE_LIST=1` to gate the listing route too.

The Go benchmarks live in `pkg/conftext/load_test.go`:

```sh
docker run --rm -v caddy-sf-mod:/mod -v "$PWD":/src -w /src \
  -e GOMODCACHE=/mod -e GOCACHE=/mod/gocache -e CGO_ENABLED=0 \
  caddy:2.11.9-builder-alpine \
  go test -run '^$' -bench . -benchtime 1s ./pkg/conftext/
```

`build.sh`, `Dockerfile`, `NOTICE`, and `LICENSE` are operator-owned; report
needed changes instead of editing them.
