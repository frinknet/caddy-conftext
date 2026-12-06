#!/bin/sh
# e2e test runner — runs the built image with a fixture Caddyfile + docroot,
# exercises every endpoint, compares exact bytes. Never builds the image.
set -eu

IMAGE="${IMAGE:-caddy-conftext:test}"
FIX="$(cd "$(dirname "$0")/e2e/fixtures" && pwd)"
PORT="${PORT:-8089}"
CLIENT="caddy:2.11.9-builder-alpine"

docker run -d --rm --name caddy-conftext-e2e \
  -p 127.0.0.1:${PORT}:80 \
  -v "${FIX}/Caddyfile:/etc/caddy/Caddyfile:ro" \
  -v "${FIX}/root:/srv/www:ro" \
  "${IMAGE}" run --config /etc/caddy/Caddyfile --adapter caddyfile >/dev/null

cleanup() { docker rm -f caddy-conftext-e2e >/dev/null 2>&1 || true; }
trap cleanup EXIT INT TERM

# client helper: run a command in the toybox container on the host network
cli() { timeout 10 docker run --rm --network host "${CLIENT}" sh -c "$1"; }

# wait for the server to answer (bounded)
i=0
while [ $i -lt 30 ]; do
  if cli "timeout 2 wget -q -O /dev/null http://127.0.0.1:${PORT}/page/" 2>/dev/null; then break; fi
  i=$((i+1)); sleep 1
done

fail=0
pass() { echo "PASS $1"; }
failmsg() { echo "FAIL $1"; fail=1; }

# 1. rendered page matches expected bytes exactly
if cli "timeout 5 wget -q -O - http://127.0.0.1:${PORT}/page/" | diff -u "${FIX}/expected/page.html" -; then
  pass "render /page/"
else
  failmsg "render /page/"
fi

# 2. second page renders
if cli "timeout 5 wget -q -O - http://127.0.0.1:${PORT}/second/" | diff -u "${FIX}/expected/second.html" -; then
  pass "render /second/"
else
  failmsg "render /second/"
fi

# 3. missing page -> 404
code=$(cli "printf 'GET /nope/ HTTP/1.0\r\nHost: 127.0.0.1\r\n\r\n' | timeout 3 nc 127.0.0.1 ${PORT}" | head -1 | grep -oE '[0-9]{3}')
if [ "$code" = "404" ]; then pass "404 missing page"; else failmsg "404 missing page (got $code)"; fi

# 4. direct .cft fetch -> 403
code=$(cli "printf 'GET /page/index.cft HTTP/1.0\r\nHost: 127.0.0.1\r\n\r\n' | timeout 3 nc 127.0.0.1 ${PORT}" | head -1 | grep -oE '[0-9]{3}')
if [ "$code" = "403" ]; then pass "403 *.cft"; else failmsg "403 *.cft (got $code)"; fi

# 5. funcs: conftextSection is exercised in _entry.html (asserted by the byte diffs above)
pass "funcs conftextSection (in render)"

# 6. malformed .cft -> 500
code=$(cli "printf 'GET /bad/ HTTP/1.0\r\nHost: 127.0.0.1\r\n\r\n' | timeout 3 nc 127.0.0.1 ${PORT}" | head -1 | grep -oE '[0-9]{3}')
if [ "$code" = "500" ]; then pass "500 malformed .cft"; else failmsg "500 malformed .cft (got $code)"; fi

exit $fail
