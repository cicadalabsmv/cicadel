# Independent cards component library

This is an illustrative separate Go module, not a published release or mandatory
visual system. `cards.New()` exports `cards.Card`, embedded source and CSS through
the normal app contract. `Props` requires a title; `Slots` requires `Children` and
accepts an optional `Footer`. No database is needed.

For local development, its `go.mod` replaces the framework with this checkout:

```sh
go mod tidy
go run -mod=mod github.com/cicadalabsmv/cicadel/cmd/cicadel ui check
go test -race ./...
go vet ./...
```

After source edits run the same CLI with `ui generate`. Publish a real module
version and remove machine-local replacements before distributing your own library.
A host explicitly adds `cards.New()` to InstalledApps, resolves `cards.Card` through
`cicadel.ComponentRegistry`, and injects the definition into its page factory.
Only the project app can supply a compatible override. Styles are optional; the
example publishes `static/card.css` through `App.Static` and declares it as a
required component asset. Hosts serve it at a content-hashed URL under
`/static/cards/`; resolve it with `static.URL(ctx, "cards", "card.css")`.

The executable end-to-end consumer is
[`TestExternalComponentLibrary`](../../internal/scaffold/components_test.go).
It generates a starter, installs a unique library version using a local Go proxy,
adds an override, exercises HTTP/security/isolation, and verifies compiled operation
outside the source tree. It does not depend on a public example.com release.
