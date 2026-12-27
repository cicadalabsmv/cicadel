# Cicadel compared with Django

A like-for-like measurement of the page the Cicadel documentation home page
reports. Re-run it before quoting the numbers, and update them here when they move.

## What is compared

| | Cicadel | Django |
| --- | --- | --- |
| Version | v0.1.x standard project (`startproject`) | Django 6.1.3, Python 3.14, gunicorn 27.0.0 |
| Features on | accounts, sessions, CSRF, security headers, migrations, components, JSON request logging | default `startproject` apps and middleware (auth, sessions, CSRF, messages, admin) |
| Database | PostgreSQL 18 | PostgreSQL 18 via psycopg 3 |
| Page | `/`: the starter home component with a hashed stylesheet | `/`: a template with a static stylesheet and a CSRF token |
| Mode | `CICADEL_DEBUG=false`, one process | `DEBUG=False`, gunicorn sync workers |

Gunicorn runs one worker process per CPU core to use the whole machine; Cicadel
uses every core inside one process. Django is therefore measured twice: with one
worker (smallest footprint) and with ten workers (one per core on the test machine).

## Results (2026-11-12)

Apple Silicon laptop, 10 CPU cores, macOS. `ab -n 5000 -c 16` after a 300-request warm-up.

| Measure | Cicadel | Django, 1 worker | Django, 10 workers |
| --- | --- | --- | --- |
| Memory at idle (process tree RSS) | 24 MB | 86 MB | 581 MB |
| Memory after load | 33 MB | 87 MB | 593 MB |
| Requests per second | 22,964 | 2,629 | 10,304 |
| Median response | 1 ms | 6 ms | 2 ms |
| 99th percentile response | 2 ms | 12 ms | 3 ms |
| Failed requests | 0 | 0 | 0 |

| Deployable artifact (linux/arm64) | Cicadel | Django |
| --- | --- | --- |
| Container image, on disk | 35 MB (`distroless/static` + 20 MB binary) | 320 MB (`python:3.14-slim` + packages) |
| Container image, compressed download | 7.6 MB | 62 MB |

These are single-machine measurements, not a capacity plan. The machine also ran
other work; repeat runs and compare medians before relying on a difference.

## Reproduce

1. Create a Cicadel project with `startproject`, run `migrate`, build it
   (`go build -trimpath -ldflags="-s -w" -o server .`) and start it with
   `CICADEL_DEBUG=false`, a 50-character `CICADEL_SECRET_KEY`,
   `CICADEL_ALLOWED_HOSTS=127.0.0.1`, `CICADEL_SECURE_REDIRECT=false` and
   `CICADEL_HSTS_SECONDS=0` (plain HTTP on localhost).
2. In `django/`, install `django==6.1.3 gunicorn==27.0.0 "psycopg[binary]"` into a
   virtual environment, create the `bench_django` database, run
   `python manage.py migrate`, then
   `gunicorn site_django.wsgi -b 127.0.0.1:8798 -w 1` (and `-w 10`).
3. For each server run `./measure.sh NAME URL PID`.
4. Build the images with `Dockerfile.cicadel` (next to the linux binary) and
   `Dockerfile.django` (next to `django/`), then compare `docker image ls` and
   `docker image inspect --format '{{.Size}}'`.
