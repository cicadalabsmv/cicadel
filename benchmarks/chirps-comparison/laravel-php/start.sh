#!/bin/zsh
set -euo pipefail

# Start the Laravel PHP Chirps JSON API benchmark server.
#
# Supports two server modes:
#   SERVER_MODE=octane (default): Laravel Octane + FrankenPHP persistent workers
#                                 (strict 1-vCPU parity default: OCTANE_WORKERS=1,
#                                 persistent PostgreSQL PDO connection per worker,
#                                 OPcache + tracing JIT, matching Laravel's own
#                                 framework benchmark architecture).
#   SERVER_MODE=fpm:              Classic php-fpm + nginx per-request PHP lifecycle
#                                 (OPcache + tracing JIT, PDO::ATTR_PERSISTENT).
#
# Environment knobs:
#   SERVER_MODE              octane (default) | fpm
#   HOST                     Bind host (default: 127.0.0.1)
#   PORT                     Bind port (default: 18086)
#   DATABASE_URL             PostgreSQL DSN (default: postgres://${PGUSER:-postgres}@127.0.0.1:5432/bench_chirps?sslmode=disable)
#   OCTANE_WORKERS           FrankenPHP Octane worker count in octane mode (default: 1)
#   MAX_REQUESTS             Requests per Octane worker before recycle (default: 1000000; 0 -> 1000000000)
#   FRANKENPHP_BIN           Path to frankenphp binary (default: ./frankenphp or PATH)
#   PHP_WORKERS              php-fpm static worker count / pm.max_children in fpm mode (default: 4)
#   NGINX_WORKERS            nginx worker_processes in fpm mode (default: 1)
#   DB_PERSISTENT            Enable PDO::ATTR_PERSISTENT (default: true)
#   OPCACHE_JIT              OPcache JIT mode (default: tracing)
#   OPCACHE_JIT_BUFFER_SIZE  OPcache JIT buffer size (default: 64M)
#   ACCESS_LOG               off (default, matching Cicadel REQUEST_LOG=off) | /path/to/file
#   BACKLOG                  Socket listen backlog in fpm mode (default: 2048)
#   KEEPALIVE                HTTP keep-alive timeout in seconds (default: 65)
#   KEEPALIVE_REQUESTS       Max requests per HTTP keep-alive connection in fpm mode (default: 10000)

DIR="$(cd "$(dirname "$0")" && pwd)"

SERVER_MODE="${SERVER_MODE:-octane}"
# zsh populates $HOST with the local hostname; only honour HOST if explicitly exported.
HOST="$(printenv HOST 2>/dev/null || true)"
HOST="${HOST:-127.0.0.1}"
PORT="${PORT:-18086}"
DATABASE_URL="${DATABASE_URL:-postgres://${PGUSER:-postgres}@127.0.0.1:5432/bench_chirps?sslmode=disable}"
OCTANE_WORKERS="${OCTANE_WORKERS:-1}"
MAX_REQUESTS="${MAX_REQUESTS:-1000000}"
PHP_WORKERS="${PHP_WORKERS:-4}"
NGINX_WORKERS="${NGINX_WORKERS:-1}"
DB_PERSISTENT="${DB_PERSISTENT:-true}"
OPCACHE_JIT="${OPCACHE_JIT:-tracing}"
OPCACHE_JIT_BUFFER_SIZE="${OPCACHE_JIT_BUFFER_SIZE:-64M}"
ACCESS_LOG="${ACCESS_LOG:-off}"
BACKLOG="${BACKLOG:-2048}"
KEEPALIVE="${KEEPALIVE:-65}"
KEEPALIVE_REQUESTS="${KEEPALIVE_REQUESTS:-10000}"

if [[ "$SERVER_MODE" != "octane" && "$SERVER_MODE" != "fpm" ]]; then
  echo "Invalid SERVER_MODE='$SERVER_MODE' (expected 'octane' or 'fpm')" >&2
  exit 1
fi

if [[ ! -f "$DIR/vendor/autoload.php" ]]; then
  echo "Missing $DIR/vendor/autoload.php. Install dependencies with:" >&2
  echo "  cd $DIR && composer install --no-dev --optimize-autoloader --classmap-authoritative" >&2
  exit 1
fi

if [[ ! -f "$DIR/.env" && -f "$DIR/.env.example" ]]; then
  cp "$DIR/.env.example" "$DIR/.env"
fi

ulimit -n 8192 2>/dev/null || true

export APP_ENV="production"
export APP_DEBUG="false"
export APP_URL="http://${HOST}:${PORT}"
export APP_TIMEZONE="UTC"
export LOG_CHANNEL="stderr"
export LOG_LEVEL="emergency"
export DB_CONNECTION="pgsql"
export DATABASE_URL="$DATABASE_URL"
export DB_URL="$DATABASE_URL"
export DB_SSLMODE="disable"
export DB_PERSISTENT="$DB_PERSISTENT"
export SESSION_DRIVER="array"
export CACHE_STORE="array"
export QUEUE_CONNECTION="sync"
export OCTANE_SERVER="frankenphp"
export OCTANE_WORKERS="$OCTANE_WORKERS"

RUN_DIR="$(mktemp -d /tmp/chirps-laravel-php.XXXXXX)"
FRANKENPHP_PID=""
FPM_PID=""
NGINX_PID=""
CLEANED_UP=0

terminate_tree() {
  local pid="$1"
  if [[ -z "$pid" ]] || ! kill -0 "$pid" 2>/dev/null; then
    return 0
  fi
  local children
  children=$(pgrep -P "$pid" 2>/dev/null || true)
  kill -TERM "$pid" 2>/dev/null || true
  if [[ -n "$children" ]]; then
    echo "$children" | xargs kill -TERM 2>/dev/null || true
  fi
  for _ in {1..30}; do
    if ! kill -0 "$pid" 2>/dev/null; then
      break
    fi
    sleep 0.1
  done
  if kill -0 "$pid" 2>/dev/null; then
    kill -KILL "$pid" 2>/dev/null || true
  fi
  if [[ -n "$children" ]]; then
    echo "$children" | xargs kill -KILL 2>/dev/null || true
  fi
  wait "$pid" 2>/dev/null || true
}

cleanup() {
  if (( CLEANED_UP == 1 )); then
    return 0
  fi
  CLEANED_UP=1
  terminate_tree "$FRANKENPHP_PID"
  terminate_tree "$NGINX_PID"
  terminate_tree "$FPM_PID"
  rm -rf "$RUN_DIR"
}
trap cleanup EXIT
trap 'cleanup; exit 0' INT TERM

if [[ "$SERVER_MODE" == "octane" ]]; then
  if [[ -n "${FRANKENPHP_BIN:-}" ]]; then
    :
  elif [[ -x "$DIR/frankenphp" ]]; then
    FRANKENPHP_BIN="$DIR/frankenphp"
  else
    FRANKENPHP_BIN="$(command -v frankenphp || true)"
  fi

  if [[ -z "$FRANKENPHP_BIN" || ! -x "$FRANKENPHP_BIN" ]]; then
    echo "Missing required frankenphp binary (checked $DIR/frankenphp and PATH)." >&2
    exit 1
  fi

  if [[ ! -f "$DIR/public/frankenphp-worker.php" ]]; then
    if [[ -f "$DIR/vendor/laravel/octane/src/Commands/stubs/frankenphp-worker.php" ]]; then
      cp "$DIR/vendor/laravel/octane/src/Commands/stubs/frankenphp-worker.php" "$DIR/public/frankenphp-worker.php"
    else
      echo "Missing $DIR/public/frankenphp-worker.php (is laravel/octane installed?)." >&2
      exit 1
    fi
  fi

  # Octane's frankenphp-worker.php checks ($requestCount < $maxRequests), so 0 would
  # exit immediately without handling requests. Map 0 to a very large positive count.
  EFFECTIVE_MAX_REQUESTS="$MAX_REQUESTS"
  if [[ "$EFFECTIVE_MAX_REQUESTS" == "0" ]]; then
    EFFECTIVE_MAX_REQUESTS="1000000000"
  fi

  # Rebuild Laravel production caches with FrankenPHP's embedded PHP CLI so runtime
  # DATABASE_URL, DB_PERSISTENT, and OCTANE_WORKERS are baked into bootstrap/cache/config.php.
  (
    cd "$DIR"
    "$FRANKENPHP_BIN" php-cli artisan config:cache >/dev/null
    "$FRANKENPHP_BIN" php-cli artisan route:cache >/dev/null
    "$FRANKENPHP_BIN" php-cli artisan event:cache >/dev/null
  )

  CADDY_ACCESS_BLOCK=""
  if [[ "$ACCESS_LOG" != "off" && -n "$ACCESS_LOG" ]]; then
    CADDY_ACCESS_BLOCK=$(cat <<EOF
	log {
		output file ${ACCESS_LOG}
	}
EOF
)
  fi

  # Match total PHP threads to OCTANE_WORKERS so strict 1-worker parity holds on macOS.
  cat > "$RUN_DIR/Caddyfile" <<EOF
{
	auto_https off
	admin off
	log {
		level ERROR
	}
	servers {
		timeouts {
			idle ${KEEPALIVE}s
		}
	}
	frankenphp {
		num_threads ${OCTANE_WORKERS}
		php_ini {
			short_open_tag Off
			expose_php Off
			max_execution_time 30
			memory_limit 256M
			display_errors Off
			display_startup_errors Off
			log_errors On
			error_log /dev/stderr
			zend.assertions -1
			date.timezone UTC
			realpath_cache_size 4096K
			realpath_cache_ttl 600
			opcache.enable 1
			opcache.validate_timestamps 0
			opcache.memory_consumption 128
			opcache.interned_strings_buffer 16
			opcache.max_accelerated_files 20000
			opcache.enable_file_override 1
			opcache.jit ${OPCACHE_JIT}
			opcache.jit_buffer_size ${OPCACHE_JIT_BUFFER_SIZE}
		}
		worker {
			file "${DIR}/public/frankenphp-worker.php"
			num ${OCTANE_WORKERS}
		}
	}
}

http://:${PORT} {
	bind ${HOST}
${CADDY_ACCESS_BLOCK}
	route {
		root * "${DIR}/public"

		php_server {
			index frankenphp-worker.php
			try_files {path} frankenphp-worker.php
			resolve_root_symlink
		}
	}
}
EOF

  export APP_BASE_PATH="$DIR"
  export APP_PUBLIC_PATH="$DIR/public"
  export LARAVEL_OCTANE="1"
  export MAX_REQUESTS="$EFFECTIVE_MAX_REQUESTS"
  export REQUEST_MAX_EXECUTION_TIME="30"
  export XDG_DATA_HOME="$RUN_DIR/xdg-data"
  export XDG_CONFIG_HOME="$RUN_DIR/xdg-config"
  mkdir -p "$XDG_DATA_HOME" "$XDG_CONFIG_HOME"

  "$FRANKENPHP_BIN" run --config "$RUN_DIR/Caddyfile" &
  FRANKENPHP_PID=$!

  echo "laravel-php listening on http://${HOST}:${PORT} (mode=octane server=frankenphp octane_workers=${OCTANE_WORKERS} max_requests=${EFFECTIVE_MAX_REQUESTS} db_persistent=${DB_PERSISTENT} opcache_jit=${OPCACHE_JIT}/${OPCACHE_JIT_BUFFER_SIZE} frankenphp_pid=${FRANKENPHP_PID} run_dir=${RUN_DIR})" >&2

  while kill -0 "$FRANKENPHP_PID" 2>/dev/null; do
    sleep 0.5 &
    wait $! 2>/dev/null || true
  done

  echo "FrankenPHP process exited unexpectedly (frankenphp_pid=${FRANKENPHP_PID})" >&2
  exit 1
fi

# --- SERVER_MODE=fpm (classic php-fpm + nginx) ---

# find_bin NAME FORMULA SUBDIR: NAME on PATH, else the Homebrew FORMULA's
# SUBDIR/NAME when brew is installed. Override with PHP_BIN, PHP_FPM_BIN and
# NGINX_BIN.
find_bin() {
  if command -v "$1" >/dev/null 2>&1; then
    command -v "$1"
  elif command -v brew >/dev/null 2>&1; then
    echo "$(brew --prefix "$2" 2>/dev/null)/$3/$1"
  else
    echo "$1"
  fi
}

PHP_BIN="${PHP_BIN:-$(find_bin php php bin)}"
PHP_FPM_BIN="${PHP_FPM_BIN:-$(find_bin php-fpm php sbin)}"
NGINX_BIN="${NGINX_BIN:-$(find_bin nginx nginx bin)}"

for bin in "$PHP_BIN" "$PHP_FPM_BIN" "$NGINX_BIN"; do
  if [[ ! -x "$bin" ]]; then
    echo "Missing required binary: $bin" >&2
    exit 1
  fi
done

# Rebuild Laravel production caches so runtime DATABASE_URL and DB_PERSISTENT
# are baked into bootstrap/cache/config.php without per-request .env parsing.
(
  cd "$DIR"
  "$PHP_BIN" artisan config:cache >/dev/null
  "$PHP_BIN" artisan route:cache >/dev/null
  "$PHP_BIN" artisan event:cache >/dev/null
)

FPM_SOCK="$RUN_DIR/php-fpm.sock"
FPM_PID_FILE="$RUN_DIR/php-fpm.pid"
NGINX_PID_FILE="$RUN_DIR/nginx.pid"
mkdir -p "$RUN_DIR/client_body" "$RUN_DIR/fastcgi" "$RUN_DIR/proxy" "$RUN_DIR/uwsgi" "$RUN_DIR/scgi"

cat > "$RUN_DIR/php.ini" <<EOF
[PHP]
engine = On
short_open_tag = Off
expose_php = Off
max_execution_time = 30
memory_limit = 256M
error_reporting = E_ALL & ~E_DEPRECATED & ~E_STRICT
display_errors = Off
display_startup_errors = Off
log_errors = On
error_log = /dev/stderr
zend.assertions = -1
date.timezone = UTC
realpath_cache_size = 4096K
realpath_cache_ttl = 600
variables_order = "EGPCS"
request_order = "GP"
register_argc_argv = Off

[opcache]
opcache.enable = 1
opcache.enable_cli = 0
opcache.validate_timestamps = 0
opcache.memory_consumption = 128
opcache.interned_strings_buffer = 16
opcache.max_accelerated_files = 20000
opcache.enable_file_override = 1
opcache.jit = ${OPCACHE_JIT}
opcache.jit_buffer_size = ${OPCACHE_JIT_BUFFER_SIZE}
EOF

FPM_ACCESS_LINE=""
if [[ "$ACCESS_LOG" != "off" && -n "$ACCESS_LOG" ]]; then
  FPM_ACCESS_LINE="access.log = ${ACCESS_LOG}.fpm"
fi

cat > "$RUN_DIR/php-fpm.conf" <<EOF
[global]
pid = ${FPM_PID_FILE}
error_log = /dev/stderr
log_level = error
daemonize = no

[www]
listen = ${FPM_SOCK}
listen.backlog = ${BACKLOG}
listen.mode = 0660
pm = static
pm.max_children = ${PHP_WORKERS}
pm.max_requests = 0
clear_env = no
catch_workers_output = no
${FPM_ACCESS_LINE}
EOF

NGINX_ACCESS_DIRECTIVE="access_log off;"
if [[ "$ACCESS_LOG" != "off" && -n "$ACCESS_LOG" ]]; then
  NGINX_ACCESS_DIRECTIVE="access_log ${ACCESS_LOG};"
fi

cat > "$RUN_DIR/nginx.conf" <<EOF
worker_processes ${NGINX_WORKERS};
worker_rlimit_nofile 8192;
pid ${NGINX_PID_FILE};
error_log /dev/stderr crit;

events {
    worker_connections 2048;
    multi_accept on;
}

http {
    default_type application/json;
    sendfile on;
    tcp_nopush on;
    tcp_nodelay on;
    server_tokens off;
    keepalive_timeout ${KEEPALIVE};
    keepalive_requests ${KEEPALIVE_REQUESTS};
    ${NGINX_ACCESS_DIRECTIVE}

    client_body_temp_path ${RUN_DIR}/client_body;
    fastcgi_temp_path ${RUN_DIR}/fastcgi;
    proxy_temp_path ${RUN_DIR}/proxy;
    uwsgi_temp_path ${RUN_DIR}/uwsgi;
    scgi_temp_path ${RUN_DIR}/scgi;

    server {
        listen ${HOST}:${PORT} backlog=${BACKLOG};
        server_name _;
        root ${DIR}/public;
        index index.php;

        location / {
            try_files \$uri \$uri/ /index.php?\$query_string;
        }

        location = /index.php {
            fastcgi_pass unix:${FPM_SOCK};
            fastcgi_buffer_size 16k;
            fastcgi_buffers 16 16k;
            fastcgi_read_timeout 30s;

            fastcgi_param QUERY_STRING       \$query_string;
            fastcgi_param REQUEST_METHOD     \$request_method;
            fastcgi_param CONTENT_TYPE       \$content_type;
            fastcgi_param CONTENT_LENGTH     \$content_length;
            fastcgi_param SCRIPT_NAME        /index.php;
            fastcgi_param SCRIPT_FILENAME    \$document_root/index.php;
            fastcgi_param REQUEST_URI        \$request_uri;
            fastcgi_param DOCUMENT_URI       /index.php;
            fastcgi_param DOCUMENT_ROOT      \$document_root;
            fastcgi_param SERVER_PROTOCOL    \$server_protocol;
            fastcgi_param REQUEST_SCHEME     \$scheme;
            fastcgi_param GATEWAY_INTERFACE  CGI/1.1;
            fastcgi_param SERVER_SOFTWARE    nginx/\$nginx_version;
            fastcgi_param REMOTE_ADDR        \$remote_addr;
            fastcgi_param REMOTE_PORT        \$remote_port;
            fastcgi_param SERVER_ADDR        \$server_addr;
            fastcgi_param SERVER_PORT        \$server_port;
            fastcgi_param SERVER_NAME        \$server_name;
            fastcgi_param REDIRECT_STATUS    200;
        }
    }
}
EOF

"$PHP_FPM_BIN" --nodaemonize -n -c "$RUN_DIR/php.ini" -y "$RUN_DIR/php-fpm.conf" &
FPM_PID=$!

for _ in {1..50}; do
  if [[ -S "$FPM_SOCK" ]]; then
    break
  fi
  if ! kill -0 "$FPM_PID" 2>/dev/null; then
    echo "php-fpm exited prematurely" >&2
    exit 1
  fi
  sleep 0.1
done
if [[ ! -S "$FPM_SOCK" ]]; then
  echo "php-fpm socket did not appear at $FPM_SOCK" >&2
  exit 1
fi

"$NGINX_BIN" -p "$RUN_DIR" -c "$RUN_DIR/nginx.conf" -g "daemon off;" &
NGINX_PID=$!

echo "laravel-php listening on http://${HOST}:${PORT} (mode=fpm php_workers=${PHP_WORKERS} nginx_workers=${NGINX_WORKERS} db_persistent=${DB_PERSISTENT} opcache_jit=${OPCACHE_JIT}/${OPCACHE_JIT_BUFFER_SIZE} fpm_pid=${FPM_PID} nginx_pid=${NGINX_PID} run_dir=${RUN_DIR})" >&2

# Monitor both masters; if either exits unexpectedly, clean up both and exit non-zero.
while kill -0 "$FPM_PID" 2>/dev/null && kill -0 "$NGINX_PID" 2>/dev/null; do
  sleep 0.5 &
  wait $! 2>/dev/null || true
done

echo "A managed process exited unexpectedly (fpm_pid=${FPM_PID}, nginx_pid=${NGINX_PID})" >&2
exit 1
