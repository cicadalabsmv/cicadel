# Runtime and command contracts

## Per-host lifecycle

`New` validates registration and compatibility. `Start` performs configuration checks and initializes dependencies first. Each startup returns a cleanup callback; if it acquired resources before failing, return both cleanup and the error. A failed start unwinds the failing app and prior dependencies in reverse order using a fresh bounded cleanup context.

`Run`/`Serve` manage startup and shutdown, including request draining. Library/test callers using their own server must explicitly start the host and drain requests before closing it. Apps with manifests/checks/hooks are not ready before startup. Repeated successful start/close calls do not repeat work. Construct fresh factories/hosts after a closed or failed runtime instance.

Keep hooks cancellation-aware; return errors instead of panicking. Hooks/checks must not recursively call `Start` or `Close`. A context deadline cannot forcibly stop a goroutine that ignores cancellation. Do not mutate exported application configuration after startup.

Copied descriptors protect registry containers, not closure state or filesystem implementations. Factory-owned state must remain safe under concurrent requests and separate host instances. Avoid package-global singleton resources.

## Commands and offline tooling

Runtime commands run with declared provider checks and app startup/cleanup. Do not run lifecycle-owning commands on an instance simultaneously serving HTTP. Builtin check/list/migration inspection paths do not start runtime services; migrations may need to create those services' tables first.

When writing build-time tooling such as migration generation, inspect the selected core for an explicit offline/build-command contract. Such a command must not require a database connection or start every installed service. If that contract is missing, add a small, tested core seam or provide a standalone generation entrypoint; do not smuggle offline behavior into a runtime hook.

A host builder can still accidentally connect to a database before dispatching an offline command. Keep host construction side-effect-free until command mode is known, or provide an explicit offline construction path. Document how typed model/config dependencies are supplied without live connections. The generator itself must not inspect the live database as its canonical history or call `AutoMigrate`.

## Failure behavior to prove

Choose tests relevant to the package, including:

- An invalid configuration fails before a resource is acquired.
- Missing/incompatible dependencies and namespace collisions are diagnosed.
- Partial startup failure closes acquired resources once, in reverse order, without discarding the original error.
- Graceful shutdown drains active work before cleanup; failed socket binding releases already-started resources.
- Two independently constructed hosts do not share mutable state.
- Middleware affects only its declared routes; secrets do not appear in client-facing errors.
- Runtime/offline command classification is respected, including by host construction.

Use `apptest.Check` as a lifecycle smoke check when available; add feature tests for actual behavior rather than treating it as complete certification.

## Offline build tools

Use `App.BuildCommands` for namespaced generators that must work without a runtime
or database. The manager skips runtime checks, provider validation and lifecycle
hooks; the command must validate its own inputs. Runtime and build command names
cannot collide. Hosts must inspect `Application.IsBuildCommand` before opening
connections; constructor work happens before manager dispatch. Never put database
mutations in build commands. This is a contract, not isolation from plugin code.
The `contrib/migrations/example` host demonstrates this separation and tests with
an unreachable database URL.
