# Package and host authoring

## Choose identity before writing persistence

Use a stable lowercase `App.Name` (maximum 40 characters). It owns route/command/resource namespaces and migration history. The Go module path identifies distribution, not database identity. A repository move or first-party promotion is not a reason to rename the app label.

A distributable app declares `Manifest.Module`, its release `Version`, the supported `API`, versioned `Requires`, and database `Providers` if needed. App dependency bounds use the explicit half-open interval `[Min, Before)`. All required apps must be registered; the framework does not fetch or activate them. Project-local legacy apps can omit a manifest but cannot satisfy a versioned requirement.

Inspect `AppAPIVersion` in the selected source. Do not hard-code an assumed future API version or claim that a manifest version verifies the downloaded code. Go module pins/checksums and manifests serve different purposes.

## Create the package

Typical workflow from a framework checkout:

```sh
go run ./cmd/cicadel startpackage /tmp/notices example.com/team/notices notices
cd /tmp/notices
go mod edit -replace=github.com/cicadalabsmv/cicadel=/absolute/framework/checkout
go mod tidy
go test ./...
```

The module path is an example, not an existing published dependency. Use the user's repository/module identity when known. A publishable package should pin a real framework version, remove machine-specific replacements from release configuration, document supported app API versions, and carry its own tests. Don't publish a tag/release merely to satisfy an example command unless authorized.

Within a monorepo, keep an installable battery in its own Go module, for example `contrib/<battery>`. Supply reproducible local workspace/replacement configuration and explicit CI commands for that module. Compose first-party capabilities into standard scaffolding and commands. Core composition can import these modules; preserve acyclic package imports and pin resolvable dependency versions.

## Register in a host

A generated project owns `project/apps.go` with `InstalledApps(db *gorm.DB) ([]cicadel.App, error)`. Its factory list is passed to `cicadel.New`. Existing handwritten hosts can register descriptors directly. Factories may receive a database, storage adapter, renderer or other service explicitly; there is no requirement to create a global dependency container.

```go
func InstalledApps(db *gorm.DB) ([]cicadel.App, error) {
    return []cicadel.App{
        notices.New(notices.Options{Output: os.Stdout}),
    }, nil
}
```

Install with a versioned `go get`, register, run checks, apply migrations when needed, then serve. Use `manage.go apps` to inspect manifest declarations and `go list -m all` to inspect selected code. Never put tokens or credentials in source, logs, or documentation.

## Contribution boundaries

- Manifest app routes use `appname:route` names. The factory owns/configures URL paths; registration does not silently prefix them. Check collisions with another app and with project routes.
- Command maps use local names; callers invoke `appname:command`. Builtins and existing app commands cannot be silently replaced.
- Checks use local IDs, prefixed in diagnostics. Keep checks read-only and independent of schema existence before `migrate`.
- Resources use an app-owned `fs.FS`. Embedding files does not automatically expose them on HTTP or override another app's files. Explicitly choose which assets are served.
- App middleware is route-scoped. Host-wide middleware must be an explicit host choice, with ordering documented.
- Public CSS, images and scripts use `App.Static` (served at `/static/<app>/` with hashed URLs; resolve with `static.URL`). Never add asset routes or serve `App.Resources`.
- Components use `App.Components`, required `ComponentAssets` (paths within `App.Static`), and local-project `ComponentOverrides`. Resolve definitions through `ComponentRegistry` and inject them explicitly. Run `cicadel ui generate/check`, component tests and independent consumer checks. Arbitrary files under `Resources` are not typed registration. Historical model APIs remain separately versioned.

Constructors should return descriptors and capture instance-local configuration. They must not start goroutines, open pools or execute migrations merely on import/construction. Use startup hooks for resources with a runtime lifetime.
