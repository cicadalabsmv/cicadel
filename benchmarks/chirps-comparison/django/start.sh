#!/bin/zsh
set -euo pipefail

# Start the Django Chirps JSON API benchmark server with gunicorn.
#
# Environment knobs:
#   HOST               Bind host (default: 127.0.0.1)
#   PORT               Bind port (default: 18081)
#   DATABASE_URL       PostgreSQL DSN (default: postgres://${PGUSER:-postgres}@127.0.0.1:5432/bench_chirps?sslmode=disable)
#   WORKERS            Gunicorn worker count (default: 1, matching GOMAXPROCS=1)
#   THREADS            Gunicorn threads per worker (default: 1, sync worker class)
#   CONN_MAX_AGE       Django persistent DB connection lifetime in seconds (default: 600)
#   BENCH_AUTHOR_LOAD  select_related | prefetch_related (default: select_related)
#   ACCESS_LOG         off (default, matching Cicadel REQUEST_LOG=off) | - | /path/to/file
#   BACKLOG            Socket listen backlog (default: 2048)
#   KEEPALIVE          HTTP keep-alive timeout in seconds (default: 5)

DIR="$(cd "$(dirname "$0")" && pwd)"

HOST="${HOST:-127.0.0.1}"
PORT="${PORT:-18081}"
export DATABASE_URL="${DATABASE_URL:-postgres://${PGUSER:-postgres}@127.0.0.1:5432/bench_chirps?sslmode=disable}"
export CONN_MAX_AGE="${CONN_MAX_AGE:-600}"
export BENCH_AUTHOR_LOAD="${BENCH_AUTHOR_LOAD:-select_related}"
WORKERS="${WORKERS:-1}"
THREADS="${THREADS:-1}"
ACCESS_LOG="${ACCESS_LOG:-off}"
BACKLOG="${BACKLOG:-2048}"
KEEPALIVE="${KEEPALIVE:-5}"

GUNICORN="$DIR/.venv/bin/gunicorn"
if [[ ! -x "$GUNICORN" ]]; then
  echo "Missing virtualenv at $DIR/.venv. Create it with:" >&2
  echo "  cd $DIR && uv venv --python 3.14 .venv && uv pip install --python .venv/bin/python -r requirements.txt" >&2
  exit 1
fi

ulimit -n 8192 2>/dev/null || true

ARGS=(
  chirps_site.wsgi:application
  --chdir "$DIR"
  --bind "${HOST}:${PORT}"
  --workers "$WORKERS"
  --backlog "$BACKLOG"
  --keep-alive "$KEEPALIVE"
  --no-control-socket
)

if (( THREADS > 1 )); then
  ARGS+=(--worker-class gthread --threads "$THREADS")
fi

if [[ "$ACCESS_LOG" != "off" && -n "$ACCESS_LOG" ]]; then
  ARGS+=(--access-logfile "$ACCESS_LOG")
fi

exec "$GUNICORN" "${ARGS[@]}"
