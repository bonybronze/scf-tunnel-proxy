#!/usr/bin/env bash
#
# End-to-end authenticated SOCKS5 pipeline:
#   fofa-cidr-collector (resumable) -> socks5auth -watch -> auth-feed.json
#
# Required:
#   COLLECTOR_DIR  path to a fofa-cidr-collector checkout containing
#                  fofa_cidr_collect.py and config.json
#
# Optional (defaults shown):
#   FOFA_QUERY='protocol="socks5"'
#   RUNS_DIR=$PWD/cidr_results
#   STATE_DIR=$PWD/state
#   COLLECTOR_INTERVAL=6h
#   CONCURRENCY=400
#   RATE=400
#   CANARY=www.cloudflare.com:443
#
# Any extra arguments are forwarded to socks5auth, so e.g.
#   ./run-pipeline.sh -concurrency 800 -canary example.com:443
# overrides the exported defaults.

set -euo pipefail

: "${COLLECTOR_DIR:?set COLLECTOR_DIR to the fofa-cidr-collector checkout}"
: "${FOFA_QUERY:=protocol=\"socks5\"}"
: "${RUNS_DIR:=$PWD/cidr_results}"
: "${STATE_DIR:=$PWD/state}"
: "${COLLECTOR_INTERVAL:=6h}"
: "${CONCURRENCY:=400}"
: "${RATE:=400}"
: "${CANARY:=www.cloudflare.com:443}"

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
COLLECTOR_SCRIPT="$COLLECTOR_DIR/fofa_cidr_collect.py"
COLLECTOR_CONFIG="${COLLECTOR_CONFIG:-$COLLECTOR_DIR/config.json}"
BIN="$STATE_DIR/socks5auth"
PIDFILE="$STATE_DIR/collector.pid"

if ! command -v python3 >/dev/null 2>&1; then
  echo "python3 is required for the collector" >&2
  exit 2
fi
if [[ ! -f "$COLLECTOR_SCRIPT" ]]; then
  echo "missing collector script: $COLLECTOR_SCRIPT" >&2
  exit 2
fi
if [[ ! -f "$COLLECTOR_CONFIG" ]]; then
  echo "missing collector config: $COLLECTOR_CONFIG" >&2
  exit 2
fi

mkdir -p "$RUNS_DIR" "$STATE_DIR"
chmod 700 "$STATE_DIR"
rm -f "$PIDFILE"

if [[ ! -x "$BIN" ]]; then
  ( cd "$HERE" && go build -o "$BIN" . )
fi

COLLECTOR_LOOP_PID=""
PROBER_PID=""
cleaning=0

stop_collector() {
  if [[ -n "$COLLECTOR_LOOP_PID" ]]; then
    kill "$COLLECTOR_LOOP_PID" 2>/dev/null || true
  fi
  if [[ -s "$PIDFILE" ]]; then
    kill "$(cat "$PIDFILE")" 2>/dev/null || true
  fi
  rm -f "$PIDFILE"
}

cleanup() {
  local status=$?
  if [[ "$cleaning" -eq 1 ]]; then
    return
  fi
  cleaning=1
  stop_collector
  if [[ -n "$PROBER_PID" ]]; then
    kill "$PROBER_PID" 2>/dev/null || true
  fi
  exit "$status"
}
trap cleanup EXIT INT TERM

collector_loop() {
  while true; do
    echo "[pipeline] collector start query=$FOFA_QUERY" >&2
    python3 "$COLLECTOR_SCRIPT" -c "$COLLECTOR_CONFIG" -q "$FOFA_QUERY" -o "$RUNS_DIR" &
    local pid=$!
    echo "$pid" > "$PIDFILE"
    if ! wait "$pid"; then
      echo "[pipeline] collector exited; retrying in $COLLECTOR_INTERVAL" >&2
    fi
    rm -f "$PIDFILE"
    sleep "$COLLECTOR_INTERVAL"
  done
}

collector_loop &
COLLECTOR_LOOP_PID=$!

echo "[pipeline] probing $RUNS_DIR -> $STATE_DIR/auth-feed.json" >&2

# Run the prober as a background job and wait on it: bash defers traps while a
# foreground child is running, so a foreground prober would ignore the
# pipeline's own SIGINT handling.
"$BIN" -watch \
  -input "$RUNS_DIR" \
  -output "$STATE_DIR/auth-feed.json" \
  -results "$STATE_DIR/results.ndjson" \
  -concurrency "$CONCURRENCY" \
  -rate "$RATE" \
  -canary "$CANARY" \
  "$@" &
PROBER_PID=$!

status=0
wait "$PROBER_PID" || status=$?

stop_collector
COLLECTOR_LOOP_PID=""
exit "$status"
