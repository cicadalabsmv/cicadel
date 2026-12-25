#!/usr/bin/env bash
set -euo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
export PATH="$HOME/.cargo/bin:$PATH"
export CARGO_TARGET_DIR="${CARGO_TARGET_DIR:-$DIR/target}"

HOST="${HOST:-127.0.0.1}"
PORT="${PORT:-18083}"
DATABASE_URL="${DATABASE_URL:-postgres://${PGUSER:-postgres}@127.0.0.1:5432/bench_chirps?sslmode=disable}"
DB_CONNECTION="${DB_CONNECTION:-postgres}"
DB_MAX_CONNECTIONS="${DB_MAX_CONNECTIONS:-50}"
TOKIO_WORKER_THREADS="${TOKIO_WORKER_THREADS:-1}"
APP_ENV="${APP_ENV:-production}"
APP_DEBUG="${APP_DEBUG:-false}"
APP_URL="${APP_URL:-http://${HOST}:${PORT}}"
LOG_LEVEL="${LOG_LEVEL:-off}"

BIN="$CARGO_TARGET_DIR/release/chirps-laravel-rust"
if [[ ! -x "$BIN" || "$DIR/Cargo.toml" -nt "$BIN" || -n "$(find "$DIR/src" -type f -newer "$BIN" 2>/dev/null | head -n 1)" ]]; then
  echo "Building $BIN..." >&2
  (cd "$DIR" && cargo build --release)
fi

export SERVER_HOST="$HOST"
export SERVER_PORT="$PORT"
export DATABASE_URL
export DB_CONNECTION
export DB_MAX_CONNECTIONS
export TOKIO_WORKER_THREADS
export APP_ENV
export APP_DEBUG
export APP_URL
export LOG_LEVEL

exec "$BIN" serve --host "$HOST" --port "$PORT"
