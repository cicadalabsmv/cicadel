#!/usr/bin/env bash
set -euo pipefail

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BIN="$DIR/chirps-beego"

if [[ ! -x "$BIN" || "$DIR/main.go" -nt "$BIN" || "$DIR/go.mod" -nt "$BIN" ]]; then
  (cd "$DIR" && GOWORK=off go build -trimpath -ldflags="-s -w" -o "$BIN" .)
fi

export GOMAXPROCS="${GOMAXPROCS:-1}"
export PORT="${PORT:-18082}"
export DATABASE_URL="${DATABASE_URL:-postgres://${PGUSER:-postgres}@127.0.0.1:5432/bench_chirps?sslmode=disable}"
export MAX_OPEN_CONNS="${MAX_OPEN_CONNS:-50}"
export MAX_IDLE_CONNS="${MAX_IDLE_CONNS:-50}"

exec "$BIN" "$@"
