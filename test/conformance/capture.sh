#!/usr/bin/env bash
# Re-captures every SDK fixture: starts the capture server, runs all Python, Node and browser
# scenarios against it and writes raw requests to test/conformance/fixtures/<sdk>/<scenario>/.
# Needs: go, uv, node, pnpm, and a local Chromium (see README). No network is used except
# package installs from PyPI/npm; nothing is sent to sentry.io.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
FIXTURES="$HERE/fixtures"
TMP="$(mktemp -d)"
LOG="$TMP/capture.log"
SERVER_PID=""
cleanup() { [ -n "$SERVER_PID" ] && kill "$SERVER_PID" 2>/dev/null || true; rm -rf "$TMP"; }
trap cleanup EXIT

echo "==> building capture server"
(cd "$ROOT" && go build -o "$TMP/capture" ./test/conformance/capture)

# Remove old raw captures only (expect.yml files live next to them and are kept).
mkdir -p "$FIXTURES"
for sdk in python node browser; do
  find "$FIXTURES/$sdk" -type f \( -name 'request*.json' -o -name 'body*.bin' \) -delete 2>/dev/null || true
done
rm -rf "$FIXTURES/browser/_sourcemaps"

echo "==> starting capture server"
"$TMP/capture" -addr 127.0.0.1:0 -out "$FIXTURES" >"$LOG" 2>&1 &
SERVER_PID=$!
for _ in $(seq 1 50); do grep -q '^PORT=' "$LOG" 2>/dev/null && break; sleep 0.1; done
PORT="$(sed -n 's/^PORT=//p' "$LOG" | head -1)"
[ -n "$PORT" ] || { echo "capture server did not start"; cat "$LOG"; exit 1; }
echo "    listening on 127.0.0.1:$PORT"

echo "==> Python scenarios"
cd "$HERE/python"
uv sync --quiet
for s in $(uv run --quiet python run.py 0 --list); do
  echo "    python/$s"
  if [ "$s" = compression_br ]; then
    # brotli is optional: when installed the SDK switches to br by default, so only this scenario gets it.
    uv run --quiet --with brotli==1.2.0 python run.py "$PORT" "$s" 2>/dev/null
  else
    uv run --quiet python run.py "$PORT" "$s" 2>/dev/null
  fi
done

echo "==> Node scenarios"
cd "$HERE/js"
pnpm install --frozen-lockfile --silent
for s in $(node node-scenarios.mjs 0 --list); do
  echo "    node/$s"
  node node-scenarios.mjs "$PORT" "$s" >/dev/null 2>&1 || true # sessions_crashed exits non-zero by design
done

echo "==> browser scenarios"
node build-browser.mjs >/dev/null 2>&1
node browser-scenarios.mjs "$PORT"
mkdir -p "$FIXTURES/browser/_sourcemaps"
cp browser-dist/app.min.js browser-dist/app.min.js.map "$FIXTURES/browser/_sourcemaps/"

echo "==> scrub check (decoded bodies and request files)"
cd "$HERE/python"
uv run --quiet --with brotli==1.2.0 python summarize.py "$FIXTURES" --check-scrub "$USER" "$(hostname -s)" "/Users/" || {
  echo "WARNING: machine-specific strings found, see above"; }
grep -rIl -e "/Users/" -e "$USER" "$FIXTURES/browser/_sourcemaps" 2>/dev/null && echo "WARNING: scrub hit in source maps" || true

echo "==> summary"
uv run --quiet --with brotli==1.2.0 python summarize.py "$FIXTURES"

echo "==> done. Fixtures: $FIXTURES"
