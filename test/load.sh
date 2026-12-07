#!/bin/sh
# load.sh — bounded load test against the shipped image.
#
# It does not build the image: it starts `<slug>:test` (what ./build.sh
# produces) with a generated Caddyfile and document root, publishes the port on
# the host, then drives concurrent load from a stdlib-only Go generator run in
# the builder container. No host Go toolchain is used, and the generator needs
# no network (no module downloads).
#
# Scenarios: one cached document render (GET /page/) and a directory listing
# (GET /list/). The generator reports mean and p50/p90/p95/p99 latency plus
# median throughput across trials.
#
#   DURATION=5 WORKERS=50 ./test/load.sh
#
# TARGET_RPS gates scenario 1 (default 20000); set GATE_LIST=1 to gate the
# directory listing too. Requires a Linux host: the load container uses
# --network host to reach the published port on 127.0.0.1.
set -eu

TMP=$(mktemp -d /tmp/caddy-conftext-load-XXXXXX)
PORT="${LOAD_PORT:-9098}"
SLUG=$(sed -n '1s/^[^:]*: //p' ./NOTICE)
IMAGE="${LOAD_IMAGE:-${SLUG}:test}"
BUILDER="${LOAD_BUILDER:-caddy:2.11.9-builder-alpine}"
CONTAINER_NAME="caddyconftext-load-runner"
DURATION="${DURATION:-5}"
WORKERS="${WORKERS:-50}"
DOCS="${LOAD_DOCS:-64}"
TARGET_RPS="${TARGET_RPS:-20000}"
GATE_LIST="${GATE_LIST:-0}"

cleanup() {
	docker rm -f "$CONTAINER_NAME" 2>/dev/null || true
	rm -rf "$TMP"
}
trap cleanup EXIT

if ! docker image inspect "$IMAGE" >/dev/null 2>&1; then
	echo "image $IMAGE not found; run ./build.sh first" >&2
	exit 1
fi

# ── Fixtures: one template set, DOCS documents in one directory ────
mkdir -p "$TMP/root/guides" "$TMP/root/page" "$TMP/load"

cat > "$TMP/root/_entry.html" << 'HTML'
<!DOCTYPE html>
<html>
<head><title>{{ .title }}</title></head>
<body><main>{{ .text.text }}</main>
HTML

cat > "$TMP/root/_list.html" << 'HTML'
{{ range $filename, $doc := conftextList "guides" ".cft" }}<i>{{ $filename }}={{ $doc.title }}</i>{{ end }}
HTML

i=0
while [ "$i" -lt "$DOCS" ]; do
	{
		printf '%s\n' '---'
		printf 'title: Doc %s\n' "$i"
		printf '%s\n' '---'
		printf 'body %s\n' "$i"
	} > "$TMP/root/guides/doc$i.cft"
	i=$((i + 1))
done

cat > "$TMP/root/page/index.cft" << 'CFT'
---
title: Load Page
---
Hello from load.
CFT

cat > "$TMP/Caddyfile" << 'CADDY'
{
	admin off
}

:80 {
	root * /srv/www

	@conftextDirect path *.cft
	respond @conftextDirect 403

	conftext {path}/index.cft {
		template _entry.html
	}

	@listpath path /list/
	conftext @listpath guides/doc0.cft {
		template _list.html
	}

	@healthpath path /health
	respond @healthpath "ok" 200

	file_server
}
CADDY

# ── Load generator: stdlib only, no module downloads ─────
cat > "$TMP/load/go.mod" << 'MOD'
module caddyconftext-load

go 1.21
MOD

cat > "$TMP/load/main.go" << 'GO'
package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

func envInt(k string, def int) int {
	if v := os.Getenv(k); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return def
}

func main() {
	target := os.Getenv("LOAD_URL")
	if target == "" {
		fmt.Fprintln(os.Stderr, "LOAD_URL is required")
		os.Exit(2)
	}
	workers := envInt("LOAD_WORKERS", 50)
	dur := time.Duration(envInt("LOAD_DURATION", 5)) * time.Second
	warmup := time.Duration(envInt("LOAD_WARMUP", 1)) * time.Second
	trials := envInt("LOAD_TRIALS", 3)
	targetRPS := 0.0
	if v := os.Getenv("LOAD_TARGET_RPS"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f >= 0 {
			targetRPS = f
		}
	}

	tr := &http.Transport{
		MaxIdleConns:        workers,
		MaxIdleConnsPerHost: workers,
	}
	client := &http.Client{Transport: tr, Timeout: 20 * time.Second}

	// runOnce drives workers for one window and returns ok, fail and per-worker
	// latencies. The caller decides whether the window counts.
	runOnce := func(d time.Duration) (int64, int64, [][]time.Duration) {
		var ok, fail int64
		lat := make([][]time.Duration, workers)
		deadline := time.Now().Add(d)
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				for time.Now().Before(deadline) {
					req, err := http.NewRequest("GET", target, nil)
					if err != nil {
						atomic.AddInt64(&fail, 1)
						continue
					}
					t0 := time.Now()
					resp, err := client.Do(req)
					if err != nil {
						atomic.AddInt64(&fail, 1)
						continue
					}
					io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
					lat[w] = append(lat[w], time.Since(t0))
					if resp.StatusCode >= 200 && resp.StatusCode < 300 {
						atomic.AddInt64(&ok, 1)
					} else {
						atomic.AddInt64(&fail, 1)
					}
				}
			}(w)
		}
		wg.Wait()
		return ok, fail, lat
	}

	// Warm up connections and the ModTime cache so the first measured trial is
	// not skewed by cold-start setup. The result is discarded.
	if warmup > 0 {
		runOnce(warmup)
	}

	// Measure several back-to-back trials and report the median throughput, so
	// a single noisy window (host CPU, thermal) does not decide the number.
	rates := make([]float64, 0, trials)
	all := make([]time.Duration, 0, workers*trials*64)
	var totalOK, totalFail int64
	for t := 0; t < trials; t++ {
		start := time.Now()
		ok, fail, lat := runOnce(dur)
		elapsed := time.Since(start)
		totalOK += ok
		totalFail += fail
		if elapsed > 0 {
			rates = append(rates, float64(ok)/elapsed.Seconds())
		}
		for _, s := range lat {
			all = append(all, s...)
		}
	}

	sort.Float64s(rates)
	median := 0.0
	if len(rates) > 0 {
		median = rates[len(rates)/2]
	}
	sort.Slice(all, func(i, j int) bool { return all[i] < all[j] })
	pct := func(p float64) string {
		if len(all) == 0 {
			return "-"
		}
		i := int(p * float64(len(all)-1))
		return fmt.Sprintf("%.2fms", float64(all[i].Microseconds())/1000.0)
	}
	mean := func() string {
		if len(all) == 0 {
			return "-"
		}
		var sum time.Duration
		for _, d := range all {
			sum += d
		}
		return fmt.Sprintf("%.2fms", float64(sum.Microseconds())/1000.0/float64(len(all)))
	}

	total := totalOK + totalFail
	errPct := 0.0
	if total > 0 {
		errPct = 100 * float64(totalFail) / float64(total)
	}
	fmt.Printf("  target=%s workers=%d duration=%s trials=%d warmup=%s\n", target, workers, dur, trials, warmup)
	fmt.Printf("  requests=%d ok=%d fail=%d (%.1f%% errors)\n", total, totalOK, totalFail, errPct)
	fmt.Printf("  throughput median=%.0f req/s (min=%.0f max=%.0f) across %d trials\n", median, rates[0], rates[len(rates)-1], len(rates))
	fmt.Printf("  latency mean=%s p50=%s p90=%s p95=%s p99=%s\n", mean(), pct(0.50), pct(0.90), pct(0.95), pct(0.99))
	if totalOK == 0 {
		os.Exit(1)
	}
	if targetRPS > 0 && median < targetRPS {
		fmt.Printf("  MISS target %.0f req/s (median %.0f)\n", targetRPS, median)
		os.Exit(3)
	}
	fmt.Printf("  HIT target %.0f req/s\n", targetRPS)
}
GO

echo "=== Starting Caddy container ($IMAGE) ==="
docker run -d \
	--name "$CONTAINER_NAME" \
	-v "$TMP/Caddyfile:/etc/caddy/Caddyfile:ro" \
	-v "$TMP/root:/srv/www:ro" \
	-p "$PORT:80" \
	"$IMAGE" \
	run --config /etc/caddy/Caddyfile --adapter caddyfile >/dev/null

echo "=== Waiting for Caddy ==="
READY=0
n=0
while [ "$n" -lt 10 ]; do
	if timeout 15 docker run --rm --network host "$BUILDER" \
		sh -c "timeout 2 wget -q -O /dev/null http://127.0.0.1:$PORT/health" 2>/dev/null; then
		READY=1
		echo "Caddy ready after ${n}s"
		break
	fi
	n=$((n + 1))
	sleep 1
done
if [ "$READY" -ne 1 ]; then
	echo "Caddy did not become ready" >&2
	docker logs "$CONTAINER_NAME" 2>&1 | tail -20 | sed 's/^/  /' >&2
	exit 1
fi

run_load() {
	_url="$1"
	_target="$2"
	timeout 300 docker run --rm --network host \
		-v "$TMP/load:/work" \
		-v caddy-sf-mod:/mod \
		-e GOMODCACHE=/mod \
		-e GOCACHE=/mod/gocache \
		-e CGO_ENABLED=0 \
		-e LOAD_URL="$_url" \
		-e LOAD_DURATION="$DURATION" \
		-e LOAD_WORKERS="$WORKERS" \
		-e LOAD_TRIALS="${LOAD_TRIALS:-3}" \
		-e LOAD_WARMUP="${LOAD_WARMUP:-1}" \
		-e LOAD_TARGET_RPS="$_target" \
		-e GOMAXPROCS="${LOAD_GOMAXPROCS:-4}" \
		-w /work "$BUILDER" \
		go run .
}

rc=0

echo ""
echo "=== Scenario 1: one cached document (GET /page/) ==="
run_load "http://127.0.0.1:$PORT/page/" "$TARGET_RPS" || rc=1

echo ""
echo "=== Scenario 2: directory listing (GET /list/, $DOCS docs) ==="
run_load "http://127.0.0.1:$PORT/list/" "$GATE_LIST" || rc=1

echo ""
if [ "$rc" -eq 0 ]; then
	echo "=== Done: target met ==="
else
	echo "=== Done: target missed (see MISS lines above) ==="
fi
exit $rc