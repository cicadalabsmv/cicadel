#!/usr/bin/env bash
set -euo pipefail

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
export PATH="$HOME/.cargo/bin:$PATH"
export CARGO_TARGET_DIR="${CARGO_TARGET_DIR:-$DIR/target}"

HOST="${HOST:-127.0.0.1}"
PORT="${PORT:-18084}"
DATABASE_URL="${DATABASE_URL:-postgres://${PGUSER:-postgres}@127.0.0.1:5432/bench_chirps?sslmode=disable}"
MAX_OPEN_CONNS="${MAX_OPEN_CONNS:-50}"
ROCKET_WORKERS="${ROCKET_WORKERS:-1}"
ROCKET_LOG_LEVEL="${ROCKET_LOG_LEVEL:-off}"
ROCKET_PROFILE="${ROCKET_PROFILE:-release}"

BIN="$CARGO_TARGET_DIR/release/chirps-rocket"
needs_build=0
if [[ ! -x "$BIN" || "$DIR/Cargo.toml" -nt "$BIN" || "$DIR/Cargo.lock" -nt "$BIN" ]]; then
  needs_build=1
elif [[ -n "$(find "$DIR/src" -type f -name '*.rs' -newer "$BIN" -print -quit)" ]]; then
  needs_build=1
fi

if [[ "$needs_build" -eq 1 ]]; then
  echo "Building $BIN..." >&2
  (cd "$DIR" && cargo build --release)
fi

export HOST
export PORT
export DATABASE_URL
export MAX_OPEN_CONNS
export ROCKET_ADDRESS="$HOST"
export ROCKET_PORT="$PORT"
export ROCKET_WORKERS
export ROCKET_LOG_LEVEL
export ROCKET_PROFILE

exec "$BIN" "$@"
