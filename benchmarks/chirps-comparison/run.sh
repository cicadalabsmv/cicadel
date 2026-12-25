#!/bin/zsh
set -euo pipefail

# Reproducible runner for one Chirps benchmark configuration.
# Measures idle RSS (MB), peak RSS during load (MB), and k6 per-10s-window results.
#
# Environment knobs:
#   NAME               Label for this run (default: baseline)
#   DATABASE_URL       PostgreSQL connection string (default: postgres://${PGUSER:-postgres}@127.0.0.1:5432/bench_chirps?sslmode=disable)
#   ADDR               Listen address (default: 127.0.0.1:8080)
#   GOMAXPROCS         CPU limit for server process (default: 1)
#   GOGC               Go GC target percent (default: 100)
#   GOMEMLIMIT         Go soft memory limit (default: unset)
#   MAX_OPEN_CONNS     CICADEL_MAX_OPEN_CONNS (default: 10)
#   MAX_IDLE_CONNS     CICADEL_MAX_IDLE_CONNS (default: 5)
#   AUTHOR_LOAD        preload | joins (default: preload)
#   PREPARE_STMT       false | true (default: false)
#   REQUEST_LOG        off | discard | stderr (default: off)
#   MODE               ramp | sustained (default: ramp)
#   PAGINATION         offset | cursor (default: offset)
#   START_RATE         Initial k6 arrival rate RPS (default: 200)
#   MAX_RATE           Final k6 arrival rate RPS (default: 6000)
#   RAMP_SECONDS       Ramp duration in seconds (default: 120)
#   SUSTAINED_RATE     Constant RPS for MODE=sustained (default: 1500)
#   SUSTAINED_SECONDS  Duration for MODE=sustained (default: 30)
#   PREALLOC_VUS       Initial k6 VUs (default: 150)
#   MAX_VUS            Maximum k6 VUs (default: 1000)

DIR="$(cd "$(dirname "$0")" && pwd)"
NAME="${NAME:-baseline}"
DATABASE_URL="${DATABASE_URL:-postgres://${PGUSER:-postgres}@127.0.0.1:5432/bench_chirps?sslmode=disable}"
ADDR="${ADDR:-127.0.0.1:8080}"
SERVER_GOMAXPROCS="${GOMAXPROCS:-1}"
SERVER_GOGC="${GOGC:-100}"
SERVER_GOMEMLIMIT="${GOMEMLIMIT:-}"
MAX_OPEN_CONNS="${MAX_OPEN_CONNS:-10}"
MAX_IDLE_CONNS="${MAX_IDLE_CONNS:-5}"
AUTHOR_LOAD="${AUTHOR_LOAD:-preload}"
PREPARE_STMT="${PREPARE_STMT:-false}"
REQUEST_LOG="${REQUEST_LOG:-off}"
MODE="${MODE:-ramp}"
PAGINATION="${PAGINATION:-offset}"
START_RATE="${START_RATE:-200}"
MAX_RATE="${MAX_RATE:-6000}"
RAMP_SECONDS="${RAMP_SECONDS:-120}"
SUSTAINED_RATE="${SUSTAINED_RATE:-1500}"
SUSTAINED_SECONDS="${SUSTAINED_SECONDS:-30}"
PREALLOC_VUS="${PREALLOC_VUS:-150}"
MAX_VUS="${MAX_VUS:-1000}"

BIN="$DIR/chirps-bench"
if [[ ! -x "$BIN" ]]; then
  echo "Building $BIN..."
  (cd "$DIR" && GOWORK=off go build -trimpath -ldflags="-s -w" -o "$BIN" .)
fi

# Raise fd limit in this shell so k6 + server have plenty of sockets.
ulimit -n 8192 2>/dev/null || true

rss_mb() {
  local kb
  kb=$(ps -o rss= -p "$1" 2>/dev/null | tr -d ' ' || echo 0)
  awk -v k="${kb:-0}" 'BEGIN { printf "%.1f", k / 1024.0 }'
}

SERVER_ENV=(
  "DATABASE_URL=$DATABASE_URL"
  "CICADEL_DEBUG=false"
  "CICADEL_ALLOWED_HOSTS=127.0.0.1,localhost"
  "CICADEL_ADDRESS=$ADDR"
  "CICADEL_MAX_OPEN_CONNS=$MAX_OPEN_CONNS"
  "CICADEL_MAX_IDLE_CONNS=$MAX_IDLE_CONNS"
  "BENCH_AUTHOR_LOAD=$AUTHOR_LOAD"
  "BENCH_PREPARE_STMT=$PREPARE_STMT"
  "BENCH_REQUEST_LOG=$REQUEST_LOG"
  "GOGC=$SERVER_GOGC"
)
if [[ "$SERVER_GOMAXPROCS" != "auto" ]]; then
  SERVER_ENV+=("GOMAXPROCS=$SERVER_GOMAXPROCS")
fi
if [[ -n "$SERVER_GOMEMLIMIT" ]]; then
  SERVER_ENV+=("GOMEMLIMIT=$SERVER_GOMEMLIMIT")
fi

LOG_TARGET="/tmp/chirps-bench-${NAME}.stderr"
if [[ "$REQUEST_LOG" == "stderr" ]]; then
  LOG_TARGET="/dev/null"
fi

echo "========================================================================"
echo "RUN: $NAME"
echo "CONFIG: GOMAXPROCS=$SERVER_GOMAXPROCS GOGC=$SERVER_GOGC GOMEMLIMIT=${SERVER_GOMEMLIMIT:-unset} pool=${MAX_OPEN_CONNS}/${MAX_IDLE_CONNS} author_load=$AUTHOR_LOAD prepare_stmt=$PREPARE_STMT request_log=$REQUEST_LOG pagination=$PAGINATION mode=$MODE"
echo "========================================================================"

env "${SERVER_ENV[@]}" "$BIN" 2>"$LOG_TARGET" &
SERVER_PID=$!

cleanup() {
  if kill -0 "$SERVER_PID" 2>/dev/null; then
    kill "$SERVER_PID" 2>/dev/null || true
    wait "$SERVER_PID" 2>/dev/null || true
  fi
}
trap cleanup EXIT

# Wait for server readiness
for _ in {1..50}; do
  if curl -sf -H "Accept: application/json" "http://${ADDR}/api/v1/chirps/1/" >/dev/null 2>&1; then
    break
  fi
  sleep 0.1
done
if ! curl -sf -H "Accept: application/json" "http://${ADDR}/api/v1/chirps/1/" >/dev/null 2>&1; then
  echo "Server failed to become ready. Stderr:"
  cat "$LOG_TARGET" 2>/dev/null || true
  exit 1
fi

IDLE_RSS=$(rss_mb "$SERVER_PID")
echo "RSS_IDLE_MB=$IDLE_RSS"

# Sample RSS every second while k6 runs
RSS_FILE="/tmp/chirps-bench-${NAME}.rss"
rm -f "$RSS_FILE"
(
  while kill -0 "$SERVER_PID" 2>/dev/null; do
    ps -o rss= -p "$SERVER_PID" 2>/dev/null | tr -d ' ' >> "$RSS_FILE" || true
    sleep 1
  done
) &
MONITOR_PID=$!

k6 run --quiet \
  -e BASE_URL="http://${ADDR}" \
  -e MODE="$MODE" \
  -e PAGINATION="$PAGINATION" \
  -e START_RATE="$START_RATE" \
  -e MAX_RATE="$MAX_RATE" \
  -e RAMP_SECONDS="$RAMP_SECONDS" \
  -e SUSTAINED_RATE="$SUSTAINED_RATE" \
  -e SUSTAINED_SECONDS="$SUSTAINED_SECONDS" \
  -e PREALLOC_VUS="$PREALLOC_VUS" \
  -e MAX_VUS="$MAX_VUS" \
  "$DIR/load.js"

kill "$MONITOR_PID" 2>/dev/null || true
wait "$MONITOR_PID" 2>/dev/null || true

END_RSS=$(rss_mb "$SERVER_PID")
PEAK_RSS=$(awk 'BEGIN{m=0} {if($1+0>m) m=$1+0} END{printf "%.1f", m/1024.0}' "$RSS_FILE" 2>/dev/null || echo "$END_RSS")
rm -f "$RSS_FILE" "/tmp/chirps-bench-${NAME}.stderr"

echo "RSS_SUMMARY: idle=${IDLE_RSS}MB peak=${PEAK_RSS}MB end=${END_RSS}MB"
