#!/bin/zsh
set -euo pipefail

# Sequential, apples-to-apples 1-vCPU Chirps API head-to-head benchmark sweep
# across all seven frameworks (Rocket + SeaORM 2.0, Laravel Rust, Cicadel,
# Beego, Rails, Vanilla Django gthread, Laravel PHP Octane/FrankenPHP) against
# the same PostgreSQL `bench_chirps` database and `k6` load.js script.
#
# Usage:
#   ./sweep.sh                            # Run all 10 primary 1-vCPU configurations
#   ONLY=rocket_seaorm_offset ./sweep.sh  # Run a single named configuration
#   INCLUDE_EXTRA=1 ./sweep.sh            # Also run Django sync, Laravel PHP fpm 1w/4w, Laravel Rust pool=10
#
# Environment knobs:
#   DATABASE_URL           PostgreSQL DSN (default: postgres://${PGUSER:-postgres}@127.0.0.1:5432/bench_chirps?sslmode=disable)
#   COOLDOWN_SECONDS       Pause between runs in seconds (default: 5)
#   ONLY                   Run only this single case name
#   INCLUDE_EXTRA          Set to 1 to include legacy/reference runs (default: 0)
#   START_RATE_OVERRIDE    Optional override for start_rate (useful with ONLY=...)
#   MAX_RATE_OVERRIDE      Optional override for max_rate
#   RAMP_SECONDS_OVERRIDE  Optional override for ramp_seconds
#   PREALLOC_VUS_OVERRIDE  Optional override for prealloc_vus
#   MAX_VUS_OVERRIDE       Optional override for max_vus

DIR="$(cd "$(dirname "$0")" && pwd)"
LOAD_JS="$DIR/load.js"
DATABASE_URL="${DATABASE_URL:-postgres://${PGUSER:-postgres}@127.0.0.1:5432/bench_chirps?sslmode=disable}"
COOLDOWN_SECONDS="${COOLDOWN_SECONDS:-5}"
ONLY="${ONLY:-}"
INCLUDE_EXTRA="${INCLUDE_EXTRA:-0}"

ulimit -n 8192 2>/dev/null || true

CICADEL_BIN="$(mktemp -u /tmp/chirps-cicadel.XXXXXX)"
CURRENT_PID=""
CURRENT_MONITOR=""
CURRENT_ERR=""
CURRENT_RSS=""
CURRENT_K6ERR=""

collect_descendants() {
  local root="$1"
  local -a queue=("$root")
  local -a desc=()
  local pid child
  local -a children
  while (( ${#queue[@]} > 0 )); do
    pid="${queue[1]}"
    queue=("${queue[@]:1}")
    children=(${(f)"$(pgrep -P "$pid" 2>/dev/null || true)"})
    for child in "${children[@]}"; do
      if [[ -n "$child" ]]; then
        desc+=("$child")
        queue+=("$child")
      fi
    done
  done
  if (( ${#desc[@]} > 0 )); then
    print -r -- "${(j: :)desc}"
  fi
}

stop_current_server() {
  if [[ -n "$CURRENT_MONITOR" ]] && kill -0 "$CURRENT_MONITOR" 2>/dev/null; then
    kill "$CURRENT_MONITOR" 2>/dev/null || true
    wait "$CURRENT_MONITOR" 2>/dev/null || true
  fi
  CURRENT_MONITOR=""

  if [[ -n "$CURRENT_PID" ]]; then
    local -a descendants remaining
    local alive d p
    descendants=(${=:-$(collect_descendants "$CURRENT_PID")})

    if kill -0 "$CURRENT_PID" 2>/dev/null; then
      kill -TERM "$CURRENT_PID" 2>/dev/null || true
    fi

    for _ in {1..40}; do
      alive=0
      if kill -0 "$CURRENT_PID" 2>/dev/null; then
        alive=1
      fi
      for d in "${descendants[@]}"; do
        if [[ -n "$d" ]] && kill -0 "$d" 2>/dev/null; then
          alive=1
          break
        fi
      done
      if (( alive == 0 )); then
        break
      fi
      sleep 0.1
    done

    # Escalate to TERM/KILL on root and any remaining descendants (including newly spawned ones).
    remaining=("$CURRENT_PID" "${descendants[@]}" ${=:-$(collect_descendants "$CURRENT_PID")})
    for p in "${remaining[@]}"; do
      if [[ -n "$p" ]] && kill -0 "$p" 2>/dev/null; then
        kill -TERM "$p" 2>/dev/null || true
      fi
    done
    sleep 0.3
    for p in "${remaining[@]}"; do
      if [[ -n "$p" ]] && kill -0 "$p" 2>/dev/null; then
        kill -KILL "$p" 2>/dev/null || true
      fi
    done
    wait "$CURRENT_PID" 2>/dev/null || true
  fi
  CURRENT_PID=""
  rm -f "${CURRENT_ERR:-}" "${CURRENT_RSS:-}" "${CURRENT_K6ERR:-}" 2>/dev/null || true
}

cleanup_all() {
  stop_current_server
  rm -f "$CICADEL_BIN" 2>/dev/null || true
}
trap cleanup_all EXIT

check_ports_clean() {
  local listeners
  listeners=$(lsof -nP -iTCP:18080-18099 -sTCP:LISTEN 2>/dev/null || true)
  if [[ -n "$listeners" ]]; then
    echo "ERROR: Ports 18080-18099 are not clean:" >&2
    echo "$listeners" >&2
    exit 1
  fi
}

tree_rss_kb() {
  local root="$1"
  ps -axo pid=,ppid=,rss= 2>/dev/null | awk -v root="$root" '
    {
      pid = $1; ppid = $2; rss[pid] = $3
      kids[ppid] = kids[ppid] " " pid
    }
    END {
      q[1] = root; h = 1; t = 1; seen[root] = 1
      total = 0
      while (h <= t) {
        cur = q[h++]
        if (cur in rss) total += rss[cur]
        n = split(kids[cur], arr, " ")
        for (i = 1; i <= n; i++) {
          c = arr[i]
          if (c != "" && !(c in seen)) {
            seen[c] = 1
            q[++t] = c
          }
        }
      }
      print total + 0
    }
  '
}

kb_to_mb() {
  awk -v k="${1:-0}" 'BEGIN { printf "%.1f", k / 1024.0 }'
}

verify_database() {
  local counts
  counts=$(psql "$DATABASE_URL" -t -A -c "SELECT 'authors=' || count(*) FROM authors UNION ALL SELECT 'chirps=' || count(*) FROM chirps;")
  if [[ "$counts" != $'authors=10\nchirps=200' ]]; then
    echo "ERROR: bench_chirps dataset mismatch (expected authors=10, chirps=200):" >&2
    echo "$counts" >&2
    exit 1
  fi
  echo "Verified database dataset: authors=10, chirps=200"
}

rust_needs_build() {
  local crate_dir="$1"
  local bin="$2"
  if [[ ! -x "$bin" || "$crate_dir/Cargo.toml" -nt "$bin" ]]; then
    return 0
  fi
  if [[ -f "$crate_dir/Cargo.lock" && "$crate_dir/Cargo.lock" -nt "$bin" ]]; then
    return 0
  fi
  if [[ -n "$(find "$crate_dir/src" -type f -name '*.rs' -newer "$bin" -print -quit 2>/dev/null)" ]]; then
    return 0
  fi
  return 1
}

prebuild_binaries() {
  if [[ -z "$ONLY" || "$ONLY" == cicadel_* ]]; then
    echo "Pre-building Cicadel binary to $CICADEL_BIN..."
    (cd "$DIR" && GOWORK=off go build -trimpath -ldflags="-s -w" -o "$CICADEL_BIN" .)
  fi

  if [[ -z "$ONLY" || "$ONLY" == beego_* ]]; then
    local beego_bin="$DIR/beego/chirps-beego"
    if [[ ! -x "$beego_bin" || "$DIR/beego/main.go" -nt "$beego_bin" || "$DIR/beego/go.mod" -nt "$beego_bin" ]]; then
      echo "Pre-building Beego binary..."
      (cd "$DIR/beego" && GOWORK=off go build -trimpath -ldflags="-s -w" -o "$beego_bin" .)
    fi
  fi

  export PATH="$HOME/.cargo/bin:$PATH"
  if [[ -z "$ONLY" || "$ONLY" == laravel_rust_* ]]; then
    local lr_bin="$DIR/laravel-rust/target/release/chirps-laravel-rust"
    if rust_needs_build "$DIR/laravel-rust" "$lr_bin"; then
      echo "Pre-building Laravel Rust binary in $DIR/laravel-rust/target..."
      (cd "$DIR/laravel-rust" && env -u CARGO_TARGET_DIR cargo build --release)
    fi
  fi

  if [[ -z "$ONLY" || "$ONLY" == rocket_* ]]; then
    local rocket_bin="$DIR/rocket/target/release/chirps-rocket"
    if rust_needs_build "$DIR/rocket" "$rocket_bin"; then
      echo "Pre-building Rocket (SeaORM 2.0) binary in $DIR/rocket/target..."
      (cd "$DIR/rocket" && env -u CARGO_TARGET_DIR cargo build --release)
    fi
  fi
}

run_case() {
  local name="$1"
  local port="$2"
  local pagination="$3"
  local trailing_slash="$4"
  local start_rate="${START_RATE_OVERRIDE:-$5}"
  local max_rate="${MAX_RATE_OVERRIDE:-$6}"
  local ramp_seconds="${RAMP_SECONDS_OVERRIDE:-$7}"
  local prealloc_vus="${PREALLOC_VUS_OVERRIDE:-$8}"
  local max_vus="${MAX_VUS_OVERRIDE:-$9}"
  shift 9
  local cmd=("$@")

  if [[ -n "$ONLY" && "$ONLY" != "$name" ]]; then
    return 0
  fi

  check_ports_clean

  CURRENT_ERR="/tmp/chirps-sweep-${name}.stderr"
  CURRENT_RSS="/tmp/chirps-sweep-${name}.rss"
  CURRENT_K6ERR="/tmp/chirps-sweep-${name}.k6err"
  rm -f "$CURRENT_ERR" "$CURRENT_RSS" "$CURRENT_K6ERR"

  local slash=""
  if [[ "$trailing_slash" == "1" ]]; then
    slash="/"
  fi

  echo ""
  echo "========================================================================"
  echo "RUN: $name (port=$port pagination=$pagination trailing_slash=$trailing_slash ramp=${start_rate}->${max_rate}/${ramp_seconds}s vus=${prealloc_vus}/${max_vus})"
  echo "========================================================================"

  "${cmd[@]}" 2>"$CURRENT_ERR" &
  CURRENT_PID=$!

  local ready=0
  local status_code=""
  for _ in {1..150}; do
    status_code=$(curl -s -o /dev/null -w "%{http_code}" -H "Accept: application/json" "http://127.0.0.1:${port}/api/v1/chirps/1${slash}" 2>/dev/null || echo "000")
    if [[ "$status_code" == "200" ]]; then
      ready=1
      break
    fi
    if ! kill -0 "$CURRENT_PID" 2>/dev/null; then
      echo "ERROR: Server $name exited prematurely:" >&2
      cat "$CURRENT_ERR" >&2 || true
      exit 1
    fi
    sleep 0.1
  done

  if (( ready == 0 )); then
    echo "ERROR: Server $name failed to become ready on port $port (last HTTP status=$status_code):" >&2
    cat "$CURRENT_ERR" >&2 || true
    exit 1
  fi

  sleep 0.5
  local idle_kb idle_mb
  idle_kb=$(tree_rss_kb "$CURRENT_PID")
  idle_mb=$(kb_to_mb "$idle_kb")
  echo "RSS_IDLE_MB=$idle_mb (pid=$CURRENT_PID)"

  (
    while kill -0 "$CURRENT_PID" 2>/dev/null; do
      tree_rss_kb "$CURRENT_PID" >> "$CURRENT_RSS" || true
      sleep 1
    done
  ) &
  CURRENT_MONITOR=$!

  k6 run --quiet \
    -e BASE_URL="http://127.0.0.1:${port}" \
    -e MODE="ramp" \
    -e PAGINATION="$pagination" \
    -e TRAILING_SLASH="$trailing_slash" \
    -e START_RATE="$start_rate" \
    -e MAX_RATE="$max_rate" \
    -e RAMP_SECONDS="$ramp_seconds" \
    -e PREALLOC_VUS="$prealloc_vus" \
    -e MAX_VUS="$max_vus" \
    "$LOAD_JS" 2>"$CURRENT_K6ERR"

  kill "$CURRENT_MONITOR" 2>/dev/null || true
  wait "$CURRENT_MONITOR" 2>/dev/null || true
  CURRENT_MONITOR=""

  local end_kb end_mb peak_kb peak_mb
  end_kb=$(tree_rss_kb "$CURRENT_PID")
  end_mb=$(kb_to_mb "$end_kb")
  peak_kb=$(awk 'BEGIN{m=0} {if($1+0>m) m=$1+0} END{print m+0}' "$CURRENT_RSS" 2>/dev/null || echo "$end_kb")
  if (( idle_kb > peak_kb )); then peak_kb=$idle_kb; fi
  if (( end_kb > peak_kb )); then peak_kb=$end_kb; fi
  peak_mb=$(kb_to_mb "$peak_kb")

  echo "RSS_SUMMARY: idle=${idle_mb}MB peak=${peak_mb}MB end=${end_mb}MB"
  stop_current_server
  check_ports_clean

  if (( COOLDOWN_SECONDS > 0 )); then
    echo "Cooldown ${COOLDOWN_SECONDS}s..."
    sleep "$COOLDOWN_SECONDS"
  fi
}

check_ports_clean
verify_database
prebuild_binaries

# 1. Rocket — SeaORM 2.0 (1 worker, pool 50, test_before_acquire=false, find_also_related JOIN, no-slash)
run_case "rocket_seaorm_offset" 18084 offset 0 1000 25000 75 200 1000 \
  env -u CARGO_TARGET_DIR DATABASE_URL="$DATABASE_URL" HOST=127.0.0.1 PORT=18084 \
      ROCKET_WORKERS=1 MAX_OPEN_CONNS=50 ROCKET_LOG_LEVEL=off ROCKET_PROFILE=release \
  "$DIR/rocket/start.sh"

# 2. Laravel Rust — Offset (1 Tokio worker, pool 50, LTO, zero-clone views, no-slash)
run_case "laravel_rust_offset" 18083 offset 0 1000 28000 75 200 1000 \
  env -u CARGO_TARGET_DIR DATABASE_URL="$DATABASE_URL" HOST=127.0.0.1 PORT=18083 \
      TOKIO_WORKER_THREADS=1 DB_MAX_CONNECTIONS=50 LOG_LEVEL=off APP_DEBUG=false \
  "$DIR/laravel-rust/start.sh"

if [[ "$INCLUDE_EXTRA" == "1" || "$ONLY" == "laravel_rust_offset_pool10" ]]; then
  run_case "laravel_rust_offset_pool10" 18083 offset 0 1000 28000 75 200 1000 \
    env -u CARGO_TARGET_DIR DATABASE_URL="$DATABASE_URL" HOST=127.0.0.1 PORT=18083 \
        TOKIO_WORKER_THREADS=1 DB_MAX_CONNECTIONS=10 LOG_LEVEL=off APP_DEBUG=false \
    "$DIR/laravel-rust/start.sh"
fi

# 3. Laravel Rust — Cursor (1 Tokio worker, pool 50, LTO, zero-clone views, no-slash)
run_case "laravel_rust_cursor" 18083 cursor 0 1000 30000 75 200 1000 \
  env -u CARGO_TARGET_DIR DATABASE_URL="$DATABASE_URL" HOST=127.0.0.1 PORT=18083 \
      TOKIO_WORKER_THREADS=1 DB_MAX_CONNECTIONS=50 LOG_LEVEL=off APP_DEBUG=false \
  "$DIR/laravel-rust/start.sh"

# 4. Cicadel — Tuned offset (1 vCPU, pool 50/50, GOGC=400, GOMEMLIMIT=3GiB, Joins, slash)
run_case "cicadel_tuned_offset" 18080 offset 1 1000 18000 75 200 1000 \
  env DATABASE_URL="$DATABASE_URL" CICADEL_DEBUG=false CICADEL_ALLOWED_HOSTS="127.0.0.1,localhost" \
      CICADEL_ADDRESS="127.0.0.1:18080" CICADEL_MAX_OPEN_CONNS=50 CICADEL_MAX_IDLE_CONNS=50 \
      BENCH_AUTHOR_LOAD=joins BENCH_PREPARE_STMT=false BENCH_REQUEST_LOG=off \
      GOMAXPROCS=1 GOGC=400 GOMEMLIMIT=3GiB \
  "$CICADEL_BIN"

# 5. Cicadel — Tuned cursor (1 vCPU, pool 50/50, GOGC=400, GOMEMLIMIT=3GiB, Joins, slash)
run_case "cicadel_tuned_cursor" 18080 cursor 1 1000 22000 75 200 1000 \
  env DATABASE_URL="$DATABASE_URL" CICADEL_DEBUG=false CICADEL_ALLOWED_HOSTS="127.0.0.1,localhost" \
      CICADEL_ADDRESS="127.0.0.1:18080" CICADEL_MAX_OPEN_CONNS=50 CICADEL_MAX_IDLE_CONNS=50 \
      BENCH_AUTHOR_LOAD=joins BENCH_PREPARE_STMT=false BENCH_REQUEST_LOG=off \
      GOMAXPROCS=1 GOGC=400 GOMEMLIMIT=3GiB \
  "$CICADEL_BIN"

# 6. Cicadel — Baseline defaults (1 vCPU, pool 10/5, GOGC=100, Preload, slash)
run_case "cicadel_baseline" 18080 offset 1 500 14000 75 200 1000 \
  env DATABASE_URL="$DATABASE_URL" CICADEL_DEBUG=false CICADEL_ALLOWED_HOSTS="127.0.0.1,localhost" \
      CICADEL_ADDRESS="127.0.0.1:18080" CICADEL_MAX_OPEN_CONNS=10 CICADEL_MAX_IDLE_CONNS=5 \
      BENCH_AUTHOR_LOAD=preload BENCH_PREPARE_STMT=false BENCH_REQUEST_LOG=off \
      GOMAXPROCS=1 GOGC=100 \
  "$CICADEL_BIN"

# 7. Beego — Offset (1 vCPU, pool 50/50, GOGC=400, GOMEMLIMIT=3GiB, RelatedSel join, slash)
run_case "beego_offset" 18082 offset 1 1000 20000 75 200 1000 \
  env DATABASE_URL="$DATABASE_URL" HOST=127.0.0.1 PORT=18082 \
      GOMAXPROCS=1 GOGC=400 GOMEMLIMIT=3GiB MAX_OPEN_CONNS=50 MAX_IDLE_CONNS=50 \
  "$DIR/beego/start.sh"

# 8. Rails — Offset (1 vCPU / 1 Ruby GVL, production, YJIT on, eager_load, slash)
run_case "rails_offset" 18085 offset 1 200 4000 75 100 500 \
  env DATABASE_URL="$DATABASE_URL" HOST=127.0.0.1 PORT=18085 \
      WEB_CONCURRENCY=0 RAILS_MAX_THREADS=5 MAX_OPEN_CONNS=10 RUBY_YJIT_ENABLE=1 \
      LOG_LEVEL=fatal BENCH_AUTHOR_LOAD=eager_load \
  "$DIR/rails/start.sh"

# 9. Vanilla Django — gthread (1w x 4t, 1 GIL, select_related, CONN_MAX_AGE=600, slash)
run_case "django_gthread_offset" 18081 offset 1 100 2500 75 50 300 \
  env DATABASE_URL="$DATABASE_URL" HOST=127.0.0.1 PORT=18081 \
      WORKERS=1 THREADS=4 ACCESS_LOG=off CONN_MAX_AGE=600 BENCH_AUTHOR_LOAD=select_related \
  "$DIR/django/start.sh"

if [[ "$INCLUDE_EXTRA" == "1" || "$ONLY" == "django_sync" ]]; then
  run_case "django_sync" 18081 offset 1 50 2500 60 50 300 \
    env DATABASE_URL="$DATABASE_URL" HOST=127.0.0.1 PORT=18081 \
        WORKERS=1 THREADS=1 ACCESS_LOG=off CONN_MAX_AGE=600 BENCH_AUTHOR_LOAD=select_related \
    "$DIR/django/start.sh"
fi

# 10. Laravel PHP — Octane + FrankenPHP (1 worker, persistent PDO, OPcache + tracing JIT, no-slash)
run_case "laravel_php_octane_offset" 18086 offset 0 150 1500 75 100 400 \
  env DATABASE_URL="$DATABASE_URL" HOST=127.0.0.1 PORT=18086 \
      SERVER_MODE=octane OCTANE_WORKERS=1 MAX_REQUESTS=1000000 \
      DB_PERSISTENT=true OPCACHE_JIT=tracing ACCESS_LOG=off \
  "$DIR/laravel-php/start.sh"

if [[ "$INCLUDE_EXTRA" == "1" || "$ONLY" == "laravel_php_fpm_1w" ]]; then
  run_case "laravel_php_fpm_1w" 18086 offset 0 200 650 75 50 300 \
    env DATABASE_URL="$DATABASE_URL" HOST=127.0.0.1 PORT=18086 \
        SERVER_MODE=fpm PHP_WORKERS=1 NGINX_WORKERS=1 DB_PERSISTENT=true OPCACHE_JIT=tracing ACCESS_LOG=off \
    "$DIR/laravel-php/start.sh"
fi

if [[ "$INCLUDE_EXTRA" == "1" || "$ONLY" == "laravel_php_fpm_4w" ]]; then
  run_case "laravel_php_fpm_4w" 18086 offset 0 1000 2600 60 100 400 \
    env DATABASE_URL="$DATABASE_URL" HOST=127.0.0.1 PORT=18086 \
        SERVER_MODE=fpm PHP_WORKERS=4 NGINX_WORKERS=1 DB_PERSISTENT=true OPCACHE_JIT=tracing ACCESS_LOG=off \
    "$DIR/laravel-php/start.sh"
fi

echo ""
echo "Sweep complete."
