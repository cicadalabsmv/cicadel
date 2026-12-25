#!/usr/bin/env bash
set -euo pipefail

# Start the Ruby on Rails Chirps JSON API benchmark server with Puma.
#
# Environment knobs:
#   HOST               Bind host (default: 127.0.0.1)
#   PORT               Bind port (default: 18085)
#   DATABASE_URL       PostgreSQL DSN (default: postgres://${PGUSER:-postgres}@127.0.0.1:5432/bench_chirps?sslmode=disable)
#   RAILS_MAX_THREADS  Puma thread pool size (default: 5)
#   WEB_CONCURRENCY    Puma worker processes (default: 0, single Ruby process for 1-vCPU parity)
#   MAX_OPEN_CONNS     ActiveRecord connection pool size (default: max(10, RAILS_MAX_THREADS))
#   RUBY_YJIT_ENABLE   Enable Ruby YJIT (default: 1)
#   LOG_LEVEL          Rails log level (default: fatal; also accepts off/error/warn/info/debug)
#   BENCH_AUTHOR_LOAD  eager_load (default, LEFT OUTER JOIN) | includes (preload)
#   BACKLOG            TCP listen backlog (default: 2048)
#   RUBY_BIN_DIR       Directory holding the ruby to use (default: Homebrew ruby when brew exists, else PATH)

DIR="$(cd "$(dirname "$0")" && pwd)"

# Prefer RUBY_BIN_DIR, else a Homebrew Ruby (macOS ships an old system Ruby).
if [[ -z "${RUBY_BIN_DIR:-}" ]] && command -v brew >/dev/null 2>&1; then
  RUBY_BIN_DIR="$(brew --prefix ruby 2>/dev/null)/bin"
fi
if [[ -n "${RUBY_BIN_DIR:-}" && -x "$RUBY_BIN_DIR/ruby" ]]; then
  export PATH="$RUBY_BIN_DIR:$PATH"
fi

export RAILS_ENV="${RAILS_ENV:-production}"
export HOST="${HOST:-127.0.0.1}"
export PORT="${PORT:-18085}"
export DATABASE_URL="${DATABASE_URL:-postgres://${PGUSER:-postgres}@127.0.0.1:5432/bench_chirps?sslmode=disable}"
export RAILS_MAX_THREADS="${RAILS_MAX_THREADS:-5}"
export WEB_CONCURRENCY="${WEB_CONCURRENCY:-0}"
export RUBY_YJIT_ENABLE="${RUBY_YJIT_ENABLE:-1}"
export LOG_LEVEL="${LOG_LEVEL:-fatal}"
export BENCH_AUTHOR_LOAD="${BENCH_AUTHOR_LOAD:-eager_load}"
export BACKLOG="${BACKLOG:-2048}"
export BUNDLE_GEMFILE="$DIR/Gemfile"

if [[ -z "${MAX_OPEN_CONNS:-}" ]]; then
  if (( RAILS_MAX_THREADS > 10 )); then
    export MAX_OPEN_CONNS="$RAILS_MAX_THREADS"
  else
    export MAX_OPEN_CONNS=10
  fi
else
  export MAX_OPEN_CONNS
fi

ulimit -n 8192 2>/dev/null || true

cd "$DIR"

if ! bundle check >/dev/null 2>&1; then
  echo "Missing bundled gems in $DIR/vendor/bundle. Run:" >&2
  echo "  cd $DIR && bundle install" >&2
  exit 1
fi

echo "chirps-rails listening on ${HOST}:${PORT} (ruby=$(ruby -e 'print RUBY_VERSION') yjit=${RUBY_YJIT_ENABLE} workers=${WEB_CONCURRENCY} threads=${RAILS_MAX_THREADS} pool=${MAX_OPEN_CONNS} author_load=${BENCH_AUTHOR_LOAD} log_level=${LOG_LEVEL})" >&2

exec bundle exec puma -C "$DIR/config/puma.rb" "$DIR/config.ru"
