# Installable applications

Installable apps are Cicadel's first extension mechanism. A battery can begin as an independently versioned Go module, be exercised in real applications, and later become first-party maintained without acquiring a special registration path. First-party status does not automatically mean mandatory inclusion in every project.

This first implementation supports app manifests, dependency/compatibility checks, explicit registration, commands, configuration checks, route-scoped middleware, resource filesystems, PostgreSQL SQL migrations, and startup/cleanup. It also supports typed component libraries; model-generated migration contracts are separately versioned work.

## Install and register an app

Go modules own distribution and version selection. In your project, install a published module with an explicit version:

```sh
go get example.com/your-org/greetings@v0.1.0
```

This is an illustrative module path, not a package published by Cicadel. Add its factory to the generated `project/apps.go`:

```go
package project

import (
    "os"
    "github.com/cicadalabsmv/cicadel"
    greetings "example.com/your-org/greetings"
    "gorm.io/gorm"
)

func InstalledApps(db *gorm.DB) ([]cicadel.App, error) {
    return []cicadel.App{
        greetings.New(greetings.Options{
            Greeting: "Welcome",
            Output: os.Stdout,
        }),
    }, nil
}
```

`db` is supplied by the generated host for apps that need it; factories can accept explicit typed options/dependencies. They must not mutate global settings or start services during import/construction. The host calls `cicadel.New` with the returned list. `go get` alone does not activate code, routes or migrations.

```sh
go run manage.go apps
go run manage.go check
go run manage.go migrate       # only when a database is configured/needed
go run manage.go greetings:hello
go run manage.go runserver
```

Each command is normally a separate process with a fresh host. Apps with runtime hooks are started and closed around custom commands. Do not share the same live Application between a web server and a lifecycle-owning management command. Legacy local apps without manifests or startup hooks retain repeatable in-process command behavior.

The `apps` command prints manifest-declared versions, not a second dependency resolution result. Inspect the actual selected module graph with `go list -m all`; commit `go.mod` and `go.sum`. Local `replace` directives support development; review/remove machine-specific replacements before deployment. See the [Go module reference](https://go.dev/ref/mod).

## Create a separately distributable app

From the Cicadel checkout:

```sh
go run ./cmd/cicadel startpackage /tmp/greetings example.com/your-org/greetings greetings
cd /tmp/greetings
go mod edit -replace=github.com/cicadalabsmv/cicadel=/absolute/path/to/Cicadel
go mod tidy
go test ./...
```

The scaffold contains a module, typed options, manifest, named route, command, configuration check, lifecycle example, embedded resources and an `apptest.Check` test. Add `.templ` components using the [component contract](../component-ui.md); embedding files alone does not register them. To consume it locally, run `go mod edit -replace=example.com/your-org/greetings=/tmp/greetings` in the host and then `go get example.com/your-org/greetings@v0.1.0`, followed by explicit registration. Publish/tag your own module before expecting remote installations to work.

`startapp` remains available for project-local app directories. `startpackage` creates a new module for independent distribution. Existing projects can add `project/apps.go` manually and append its returned descriptors to their current `cicadel.New` call; regeneration is not required.

## Manifest and compatibility

An app's stable `Name` is a lowercase identifier, at most 40 characters. It owns namespaces and migration history. Do not change it merely because a package moves repository or becomes first-party maintained.

```go
Manifest: &cicadel.Manifest{
    Module: "example.com/your-org/comments",
    Version: "v0.3.0",
    API: cicadel.AppAPIVersion,
    Requires: []cicadel.Requirement{
        {
            Name: "accounts",
            Version: cicadel.VersionRange{Min: "v1.0.0", Before: "v2.0.0"},
        },
    },
    Providers: []string{"postgres"},
},
```

`AppAPIVersion` is currently 1 and versions the experimental app integration contract separately from Cicadel's release number. An app declares the API it targets. Dependency ranges have explicit inclusive `Min` and exclusive `Before` semantic versions; prereleases follow semantic-version ordering. This intentionally avoids a second range language/resolver. A required app must be explicitly installed and have a compatible manifest. Both `Manifest.Requires` and local `DependsOn` edges determine startup order; cycles and absent dependencies fail construction.

An exported app release must keep its manifest accurate. Go module checksums verify downloaded code; declared metadata is not a security signature. `Manifest` may be omitted only for project-local/legacy apps, which then cannot satisfy a versioned dependency requirement.

A nonempty `Providers` list means the app requires a database. Packaged migrations require that declaration. Management commands check every installed app's provider requirements before executing migrations or starting runtime work. Only PostgreSQL is currently integrated; metadata does not implement another provider. Library callers bypassing `management.Manager` must explicitly call `CheckDatabase` with the provider they supply before starting database-dependent apps.

## Contributions and ownership

| Contribution | Contract |
| --- | --- |
| Routes | Standard `urls.Route`; manifest apps must use `appname:route` names. Conflicting routes fail construction. Factories choose/configure paths; no automatic prefix rewrite. |
| Commands | `App.Commands` maps local command names to `cicadel.Command`; invoke as `appname:command`. Project commands cannot replace package commands or builtins. |
| Settings | Typed factory options owned by the app. No ambient global settings mutation or shared string-key configuration registry. |
| Checks | `App.Checks` maps local IDs to read-only configuration checks. Errors include `appname:check`; execution is sorted within dependency order. |
| Middleware | `App.Middleware` wraps that app's routes only, first declared outermost. Host middleware wraps all routes and remains an explicit host decision. |
| Components | `App.Components` exports typed definitions under the app namespace. `ComponentAssets` names required files within `Static`; the local project alone supplies compatible overrides. See [components](../component-ui.md). |
| Static files | `App.Static` is an app-owned public `fs.FS` published at `<StaticURL><appname>/` with content-hashed names, resolved through `static.URL` or `Application.Static()`, and collected offline by `collectstatic`. Namespacing prevents cross-app replacement. See [static files](../static-files.md). |
| Resources | `App.Resources` is an app-owned private `fs.FS`, accessible through `Application.Resources(appname)`. Never served, no implicit overrides or renderer assumptions. |
| Migrations | `App.Migrations` is a Goose SQL filesystem. The app label owns its history table. Migration commands do not start runtime services. |
| Lifecycle | `App.Start` receives context and returns `Cleanup`; dependencies start first and clean up last. |

`InstalledApps()` returns descriptor copies. Configuration containers are copied at construction so mutating the source maps/slices cannot rewrite a running host's registry. Filesystems and function closures are shared references and remain the author's concurrency responsibility. Treat Application settings/router fields as immutable after construction. There is no runtime hot install/uninstall.

Typed components register through `App.Components`; required assets use `App.ComponentAssets` with `Static`. The local project owns explicit compatible `ComponentOverrides`. Resolve definitions through `ComponentRegistry` and inject them into pages. Model metadata and historical migration operations remain separately versioned contracts. New batteries should use this same public boundary instead of editing core to register themselves.

## Startup and cleanup

`New` validates and builds the registry without running startup hooks. Apps with manifests, checks or hooks must be started before serving requests; otherwise they return 503. Call `Start` explicitly when mounting the application in your own HTTP server or `httptest` setup. `Run`/`Serve` handle startup and cleanup automatically, and drain active requests before releasing app resources.

`Start` runs all configuration checks before acquiring resources, then starts apps in dependency order. A failing hook should return both its error and any cleanup needed for partially acquired resources. That cleanup runs first, followed by already-started dependencies in reverse order. Cleanup uses a fresh bounded context, not the cancelled startup/request context. Errors are joined rather than losing the original failure.

Successful repeated `Start` and repeated `Close` calls do not repeat hooks. Closed instances and failed runtime startups cannot restart; create a new host with fresh factories. Validation failures before acquisition can be corrected and retried. Hooks and checks must honor cancellation, return errors rather than panic, and never recursively call `Start`/`Close`. Go cannot forcibly terminate an uncooperative hook; deadlines are cooperative.

When integrating your own HTTP server, drain requests before `Close`. Middleware, handlers and commands must not retain resources beyond the owning host's lifetime. Factories must construct instance-local state, not package-global singletons. `apptest.Check` exercises two independent constructions and idempotent start/close; it is a smoke test, not certification of the package's complete behavior.

## Migrations and app composition

Ship immutable, ordered SQL migrations within the module and embed them. Apply through the host's `migrate` command before runtime startup. Provider validation happens before any installed app's migration is applied. Migration/check/list commands do not start background workers or acquire app runtime resources. Configuration checks must not assume that migration-created tables already exist.

Runtime manifests do not select module versions automatically. Management commands use `contrib/migrations` for version dependencies, checksums, model-driven generation and recovery.

Disable an app by removing its registration. Remove its dependency/imports and run `go mod tidy` when no longer needed. Neither operation drops tables, reverses migrations or deletes stored data. Data cleanup is an explicit project operation. Renaming an app creates a different migration-history identity and requires a deliberate migration plan.

Maturing a package into a first-party `contrib` offering changes maintenance/support responsibility, not these contracts. Keep stable app identity, migration history, public configuration and namespace behavior; provide a migration guide if module paths change. First-party modules are core defaults. Module boundaries describe composition and distribution; they do not create opt-in alternatives. Django's [reusable-app model](https://docs.djangoproject.com/en/6.1/intro/reusable-apps/) is a useful precedent for self-contained distribution, not evidence that every third-party app is eventually merged into Django.

## Verification and remaining scope

The repository's external-package test generates a separate package module and a separate consumer project. A temporary file-backed Go module proxy supplies two published test versions. The consumer runs actual `go get`, version selection, compilation, package tests and HTTP tests; only the framework checkout uses a local replacement. With `CICADEL_TEST_DATABASE_URL`, the same test applies initial/upgrade migrations in PostgreSQL, preserves a data row and verifies removal leaves its data/history usable.

Other tests cover incompatible/missing dependencies, cycles, route/command ownership, registry snapshots, check failures, exactly-once startup, partial failure rollback, cleanup errors, request draining and socket-binding failure. The fixture proxy exists only for tests, not as a new Cicadel package registry.

The complete DEV-04 battery stays Partial: external localization demonstrations, model metadata, a comprehensive provider conformance harness and extraction of the existing first-party modules remain open. Installed packages are trusted Go code running with the application's privileges; they are not sandboxed. Pin/review dependencies and use the project's security/release process when changing them.

### Offline build commands

`App.BuildCommands` contributes namespaced developer tools that must run without
runtime startup, database-provider validation or global runtime checks. A name
cannot appear in both `Commands` and `BuildCommands`. Each build command validates
its own inputs and must not mutate the database. This is an execution contract,
not a sandbox against malicious plugin code.

The host must use `Application.IsBuildCommand(name)` **before** connecting to a
database or starting resources. The manager cannot undo work a host constructor
already performed. See [the migrations installable](../../contrib/migrations/README.md)
and its executable example for offline generation followed by explicit migration
application. Normal `Commands` retain runtime validation and startup/shutdown.

The repository's [installable-development skill](../skills/cicadel-installables/SKILL.md)
provides a detailed authoring, compatibility, testing and release workflow.

### Recorded model migrations

The first-party [migration installable](../../contrib/migrations/README.md) provides
build-time model discovery, immutable PostgreSQL history and a checksum-aware
runner. Follow [the project workflow](../migrations.md) to register commands as Go
tools and generate an offline entrypoint. Package runtimes can load embedded
histories through `Definition.Source`; generate changes in the package checkout.
Use the standard management commands for generation, execution and verification.
Verify module installation in a generated project without local replacements.
Released versions follow the [stability guarantee](../releases.md#stability-guarantee).

### Explicit runtime model catalog

Packages may contribute `App.Models` with `cicadel.ModelOf[Book]("book",
"library_books")`. The generic argument must be a named struct, not a pointer.
`ModelRegistry(apps)` validates these contributions offline; `Application.Models()`
returns the installed catalog in dependency order. Each entry carries its owning
app, local name, explicit table and immutable `reflect.Type`. Consumers can use
`reflect.New(entry.Type).Interface()` when they need a fresh GORM model value.

Names are app scoped. Tables and Go types have exactly one owner across the
application; aliases and competing registrations fail construction. Tables are
explicit lowercase, unqualified PostgreSQL identifiers (at most 63 bytes).
Configure GORM model table names consistently with these declarations: this
catalog does not invoke `TableName`, inspect GORM tags or infer naming strategies.
Returned slices and input descriptors cannot mutate the installed catalog.

Registration never opens a database, starts services, creates tables or runs
AutoMigrate. Recorded SQL migrations remain authoritative. This runtime catalog
is not a historical migration snapshot, and does not automatically feed the
separately versioned migration generator. Models without catalog declarations
remain usable directly through GORM. Tests in `models_test.go` cover ownership,
invalid declarations, dependency order and descriptor isolation.
