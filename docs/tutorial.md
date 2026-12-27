# Your first application

Create a project, add an app and serve its first route. Start here if you are new
to Cicadel.

You need Go 1.26.12 or later. Pure-Go SQLite works out of the box for local
development and tests; PostgreSQL 18 is supported for production and full
feature parity.

> [!NOTE]
> This tutorial uses the current release, v0.1.1. Released APIs follow the
> [stability guarantee](releases.md#stability-guarantee). See
> [what is included](releases.md#is-cicadel-ready-to-use). To confirm the newest
> tag, see [find the latest release](releases.md#find-the-latest-release).

## Ask your agent

Copy this prompt into your coding agent. Change `myapp` and the module path for your project.

```text
Read https://cicadel.dev/en/dev/llms.txt and its quick-start guide.
Create a Cicadel application in ./myapp with module example.com/myapp.
Use the Cicadel version this documentation describes and record the resolved Go dependency versions.
Add a local notes app, register it in project/apps.go, and serve GET /notes/.
Configure PostgreSQL for the standard account and migration workflow. Do not overwrite an existing project.
Run the application checks and tests, start it locally, and verify /notes/ over HTTP.
Tell me the URL, files changed, and checks that passed.
```

For another version, use the [agent setup page](ai.md). Its links and prompts follow
the documentation version selector.

## Create the project

Run these commands from the directory that will contain `myapp`:

```sh
go run github.com/cicadalabsmv/cicadel/cmd/cicadel@v0.1.1 startproject myapp example.com/myapp
cd myapp
go mod tidy
createdb myapp
cp .env.example .env
go tool cicadel secretkey
```

Open `.env`. It lists every variable the project needs, with a comment on each:

- Set `DATABASE_URL` to your PostgreSQL database.
- Paste the key that `secretkey` printed after `CICADEL_SECRET_KEY=`. The key must
  be 32 to 1024 bytes long.

`manage.go` loads `.env` at startup, and Git ignores it. Then check the
configuration, create the tables and start the server:

```sh
go run manage.go check --skip-db
go run manage.go migrate
go run manage.go check
go run manage.go runserver
```

`check --skip-db` checks settings and apps without a database, so you can fix
configuration first. `migrate` prints one line for each migration it applies and a
total:

```text
Applied accounts 001_accounts.sql
...
Applied 10 migrations.
```

Run it again and it prints `No migrations to apply.`

> [!NOTE]
> If the generated project has no `.env.example`, your release predates it. Create
> `.env` with `DATABASE_URL`, `CICADEL_DEBUG=true` and `CICADEL_SECURE_COOKIES=false`,
> and leave out `check --skip-db`.

Open `http://127.0.0.1:8000`. Stop the server with Ctrl-C before you continue.

- **Versions.** The generated `go.mod` pins the framework and `contrib/` modules
  at the CLI's release. Commit `go.mod` and `go.sum` to keep it.
- **Project CLI.** Inside the project, `go tool cicadel` runs that project's CLI.

> [!TIP]
> To follow the development branch instead, use `@main` in place of `@v0.1.1` and
> read the **dev** documentation. See [install a release](releases.md#install-a-release).

## Add and register an app

From `myapp`, create a notes app:

```sh
go tool cicadel startapp notes
```

Add the app to `project/apps.go`. Keep the core registrations:

<!-- example: quickstart/project/apps.go -->
```go
package project

import (
    "example.com/myapp/apps/notes"
    "github.com/cicadalabsmv/cicadel"
    "github.com/cicadalabsmv/cicadel/contrib/formsets"
    "gorm.io/gorm"
)

func InstalledApps(_ *gorm.DB) ([]cicadel.App, error) {
    return []cicadel.App{
        formsets.App(),
        notes.New(),
    }, nil
}
```

Change `example.com/myapp` if you chose a different module path.

Unlike Django's `INSTALLED_APPS` strings, this is a Go list of app values. Creating a
folder or importing a package does not register an app. This list does.

## Check the route

The generated `apps/notes/urls.go` connects `/notes/` to `Index`:

```go
func URLs() []urls.Route {
    return urls.Include("/notes", "notes",
        urls.Path("GET", "/", "index", Index),
    )
}
```

List the apps, run the checks and tests, then start the server:

```sh
go run manage.go apps
go run manage.go check
go test -race ./...
go run manage.go runserver
```

Fetch the route from a second terminal:

```sh
curl http://127.0.0.1:8000/notes/
# {"app":"notes"}
```

## Make changes

| File | What to change |
| --- | --- |
| `project/apps.go` | Register local and installed apps |
| `project/settings/settings.go` | Set project defaults |
| `apps/notes/urls.go` | Add routes |
| `apps/notes/views.go` | Handle requests |
| `apps/notes/models.go` | Define database models when needed |
| `project/home.templ` | Edit the homepage |
| `project/errors.templ` | Edit the 404, 500 and other [error pages](error-pages.md) |

For UI changes, install the CSS tool once. Then rebuild and check:

```sh
go tool cicadel ui css install
go tool cicadel ui build
go tool cicadel ui check --json
```

Restart the server after you rebuild. For automatic rebuilds and restarts, run
`go tool cicadel dev` instead of `runserver`.

## Choose your next step

- [Render a component](component-authoring.md).
- [Add htmx interactions](htmx.md).
- [Install a reusable app](installable-apps.md).
- [Add PostgreSQL migrations](migrations.md).
- [Start with sign-in screens](authentication.md).

## Deploy

Build the server with `go build -o bin/server .`. Then follow
[deployment configuration](operations.md).

> [!WARNING]
> `CICADEL_DEBUG=true` and `CICADEL_SECURE_COOKIES=false` are for local development
> only. Do not use them in production.
