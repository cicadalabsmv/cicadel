#!/bin/sh
# Requires a disposable PostgreSQL database; creates the host-user account.
set -eu
: "${CICADEL_TEST_DATABASE_URL:?set a disposable PostgreSQL database URL}"
package_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
framework_dir=$(CDPATH= cd -- "$package_dir/../.." && pwd)
host_dir=$(mktemp -d)
trap 'rm -rf "$host_dir"' EXIT
cd "$framework_dir"
go run ./cmd/cicadel startproject "$host_dir/app" example.com/authhost
# Exercise the JSON adapter independently of the standard browser composition.
cp "$package_dir/testdata/host_test.go.txt" "$host_dir/app/project/accounts_test.go"
cd "$host_dir/app"
go mod edit "-replace=github.com/cicadalabsmv/cicadel=$framework_dir" "-replace=github.com/cicadalabsmv/cicadel/contrib/accounts=$package_dir" "-replace=github.com/cicadalabsmv/cicadel/contrib/migrations=$framework_dir/contrib/migrations" "-replace=github.com/cicadalabsmv/cicadel/contrib/querygen=$framework_dir/contrib/querygen" "-replace=github.com/cicadalabsmv/cicadel/contrib/formsets=$framework_dir/contrib/formsets"
go mod tidy
CICADEL_DEBUG=true CICADEL_SECURE_COOKIES=false DATABASE_URL="$CICADEL_TEST_DATABASE_URL" go test -race ./...
