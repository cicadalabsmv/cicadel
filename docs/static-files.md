# Static files

Every app publishes its public CSS, images, fonts and scripts through
`App.Static`. Cicadel serves each file under the app's namespace with a
cache-busting URL, and can collect the files for a CDN or reverse proxy.

## Ask your agent

```text
Read https://cicadel.dev/en/dev/howto/static-files/index.md.
Publish [files] from [app] through App.Static. Resolve each URL in the handler
with static.URL and pass it to the component as a typed prop. Do not add a
route for static files. Run the app tests and go run manage.go collectstatic.
```

## Publish an app's files

Embed a directory and pass it as `App.Static`:

```go
//go:embed all:static
var public embed.FS

func New() cicadel.App {
    files, err := fs.Sub(public, "static")
    if err != nil {
        panic(err)
    }
    return cicadel.App{Name: "notes", Routes: URLs(), Static: files}
}
```

Generated code already does this:

- `startapp` generates this layout with an empty `static/` directory.
- The starter project publishes `project/static/` as the `project` app.
- The accounts package publishes its stylesheet as the `accounts` app.

## How files are served

A file `static/css/notes.css` in the `notes` app is available at two URLs:

| URL | Caching |
| :--- | :--- |
| `/static/notes/css/notes.3f1c9a2b7d4e.css` | `public, max-age=31536000, immutable` |
| `/static/notes/css/notes.css` | `no-cache` with a strong content `ETag` |

- **Hashed name.** The 12 characters are the start of the file's SHA-256 digest.
  The URL changes whenever the content changes.
- **App prefix.** Two apps can never publish the same path. A project cannot
  silently replace a package's file.

### What is not published

- Files and directories starting with `.` are never published.
- `App.Resources` stays private. Nothing in it is served.
- Symbolic links, duplicate app names, and an authored file whose name equals
  another file's hashed name are construction errors.

### References inside stylesheets

Every published `.css` file has its `url(...)` and `@import "..."` references
rewritten to hashed names, like Django's `ManifestStaticFilesStorage`. Fonts,
icons and background images therefore get the immutable lifetime too:

```css
/* notes/static/css/notes.css as authored */
@font-face { src: url("../fonts/inter.woff2") format("woff2"); }
.logo { background: url(/static/notes/img/logo.svg#mark); }

/* as published */
@font-face { src: url("../fonts/inter.8d2c41f07a9e.woff2") format("woff2"); }
.logo { background: url(/static/notes/img/logo.51b0e2c9d3aa.svg#mark); }
```

- Relative references resolve against the stylesheet's directory and may reach
  another app's files with `../`. Absolute references are rewritten when they
  start with the configured static URL.
- Queries and fragments (`?#iefix`, `#mark`) are kept. Quoting is kept.
- `data:` URIs, external URLs, site paths outside the static URL and files that
  are not published are left unchanged.
- A stylesheet is hashed over its rewritten content, so changing a font changes
  the stylesheet's URL as well. Imported stylesheets are processed first; an
  import cycle between stylesheets is a startup error.
- Both URLs of a stylesheet, and `collectstatic`, serve the rewritten content.

## Link to a file

Resolve URLs in the handler and pass them to components as typed props:

```go
func Index(w http.ResponseWriter, r *http.Request) {
    stylesheet, err := static.URL(r.Context(), "notes", "css/notes.css")
    if err != nil {
        response.Error(w, http.StatusInternalServerError)
        return
    }
    page := layout.Page.Call(layout.Props{Title: "Notes", Stylesheet: stylesheet},
        layout.Slots{Children: ui.Text("Notes")})
    if err := (ui.Renderer{}).HTML(r.Context(), w, http.StatusOK, page); err != nil && !ui.Committed(err) {
        response.Error(w, http.StatusInternalServerError)
    }
}
```

`static.URL` fails for an unpublished file instead of producing a broken link.

The application puts its manifest in every request context. Outside a request, use
`app.Static().URL("notes", "css/notes.css")`. Tests use the same method to find
the URL to fetch.

## Configure the URL

`settings.StaticURL` (environment: `CICADEL_STATIC_URL`) defaults to `/static/`.
It must end in `/` and must not contain a query or fragment.

| Value | Behavior |
| :--- | :--- |
| Local path, such as `/static/` or `/assets/v2/` | The application serves the files. Requests under the prefix are answered after host validation and the standard security headers, but before global middleware. |
| Absolute URL, such as `https://cdn.example.com/static/` | URLs point at that origin, and the application does not serve them. Upload `collectstatic` output there. Production requires `https`; `http` is accepted only with debug on. |

> [!WARNING]
> With a local path, registering a route under the prefix is a startup error
> while any app publishes files.

## Collect and locate files for a CDN or proxy

```sh
go run manage.go collectstatic --compress public
go run manage.go findstatic app.css
go run manage.go findstatic --json
```

`collectstatic` and `findstatic` run offline. They do not open PostgreSQL or
start app services.

- `collectstatic` writes each authored and hashed file under `public/<app>/`.
- Passing `--compress` (or `Manifest.CollectWithOptions` with `Compress: true`)
  also writes precompressed `.gz` sidecars alongside compressible hashed and
  authored assets (`.css`, `.js`, `.svg`, `.json`, `.xml`, `.txt`, `.wasm`, etc.
  when compression shrinks the file).
- When served directly by `Manifest.Handler`, precompressed assets automatically
  negotiate `Accept-Encoding: gzip` (honoring `q=0`), set `Vary: Accept-Encoding`,
  use an encoding-distinct `ETag` (`"<digest>-gzip"`), preserve the original
  `Content-Type`, and serve raw bytes for `Range` requests.
- `findstatic [QUERY...]` resolves exact `app/path` or substring matches across
  every installed app's `App.Static`, printing hashed URLs, raw sizes and
  precompressed `.gz` sizes (or JSON with `--json`).
- `htmx.Static()` exports the bundled htmx runtime as an `fs.FS` so projects
  can publish it through `App.Static` (`cicadel.App{Name: "htmx", Static: htmx.Static()}`)
  and resolve its content-hashed, precompressed URL with `htmx.ScriptURL(ctx)` /
  `htmx.ScriptFrom(ctx)`; `htmx.Handler()` and `htmx.Script()` remain supported.
- It writes `public/manifest.json`, mapping `app/path` to the hashed path.
- It writes files atomically.
- It keeps earlier hashed files, so pages from the previous release keep working
  during a rolling deployment. Delete old ones yourself when no deployed release
  references them.
- If a hashed path already exists with different bytes, it stops with an error.

Serve the hashed files with a long immutable cache lifetime and the authored
names with revalidation, matching the table above.

## Serve downloads and streams

Static files are public assets. For files a handler produces or checks access
to, such as reports, exports and uploaded documents, use the helpers in package
`response`:

```go
func export(w http.ResponseWriter, r *http.Request) {
    f, err := os.Open(path) // any io.ReadSeeker, such as bytes.NewReader
    if err != nil {
        response.Error(w, http.StatusNotFound)
        return
    }
    defer f.Close()
    info, _ := f.Stat()
    response.File(w, r, report.Title+".csv", info.ModTime(), f)
}
```

| Helper | What it does |
| :--- | :--- |
| `response.File(w, r, filename, modtime, content)` | Download: `Attachment` plus `ServeContent`. An unset `Content-Type` comes from the extension, else `application/octet-stream`; it is never sniffed. |
| `response.ServeContent(w, r, name, modtime, content)` | Wraps `http.ServeContent`: `Range`, `If-Modified-Since`, `If-None-Match`, `If-Range` and `HEAD` work. Sets `X-Content-Type-Options: nosniff`. A zero `modtime` sends no `Last-Modified`. |
| `response.Attachment(w, filename)`, `response.Inline(w, filename)` | Set `Content-Disposition` to save or to display. |
| `response.ContentDisposition(kind, filename)` | Returns the header value. |
| `response.Stream(w, contentType, func(io.Writer) error)` | Sends a `200` body written in pieces, flushing every write. |

Filenames may come from users, so the header is always injection-safe (RFC 6266):

- Only the last path element is kept, so `../../etc/passwd` becomes `passwd`.
- Control characters, CR/LF and Unicode line separators are removed.
- An empty name becomes `download`.
- The quoted `filename` is an ASCII fallback. Non-ASCII characters, quotes,
  backslashes and `%` become `_` in it.
- When the fallback differs, `filename*=UTF-8''…` (RFC 5987) carries the exact
  name, such as `ދިވެހި.pdf`.

Use `Inline` only for types a browser displays safely, such as PDF and raster
images. Serve user-uploaded HTML and SVG as attachments. Set `Content-Type` and
`ETag` before calling `ServeContent` when you know them.

`Stream` sends headers on the first non-empty write. If the callback fails before
writing, the client gets `500 Internal Server Error` and `Stream` returns the
error. After the first byte the status is fixed. `Stream` returns the error and
you log it, or `panic(http.ErrAbortHandler)` so the client sees a truncated
response instead of a complete one. `Stream` sets `Cache-Control: no-cache`,
`X-Content-Type-Options: nosniff` and `X-Accel-Buffering: no`:

```go
err := response.Stream(w, "text/event-stream", func(out io.Writer) error {
    rc := http.NewResponseController(w)
    for event := range updates {
        _ = rc.SetWriteDeadline(time.Now().Add(time.Minute)) // outlive WriteTimeout
        if _, err := fmt.Fprintf(out, "data: %s\n\n", event); err != nil {
            return err
        }
    }
    return nil
})
```

The callback should return when `r.Context()` is done. To batch small writes,
wrap `out` in a `bufio.Writer` and flush it yourself.

## Generate documents

Three packages under `docgen` build Word, Excel and PDF files. They live in
their own Go module, `github.com/cicadalabsmv/cicadel/contrib/docgen`, released with the
framework at the same version. Projects that do not generate documents never
download Chrome DevTools or Excel dependencies. Add the module at your framework
version, then import the packages you need:

```sh
go get github.com/cicadalabsmv/cicadel/contrib/docgen@v0.1.2
```

Each is a separate package, so its dependency is linked only when you import it.

| Package | Produces | Dependency |
| :--- | :--- | :--- |
| `contrib/docgen/docx` | A filled Word template | none |
| `contrib/docgen/xlsx` | A plain-data workbook | `github.com/xuri/excelize/v2` |
| `contrib/docgen/pdf` | A PDF printed from HTML | `github.com/chromedp/chromedp` and a Chrome or Chromium binary |

### Word templates

Write `{{name}}` or `{{invoice.number}}` in a `.docx` file in Word. `docx.Render`
replaces placeholders in the body, headers, footers, footnotes and endnotes.
Word often splits typed text across runs. The renderer still finds the
placeholder, and the value takes the formatting of the run where the
placeholder starts. Values are XML-escaped. A newline in a value becomes a line
break.

```go
//go:embed templates/invoice.docx
var invoiceTemplate []byte

out, err := docx.RenderBytes(invoiceTemplate, docx.Data{
    "customer": c.Name,
    "invoice":  map[string]any{"number": inv.Number, "total": inv.Total},
    "lines":    inv.Lines, // []Line{Name, Qty}: repeats rows that use {{lines.Name}}
})
if err != nil {
    return err // wraps docx.ErrMissing and names placeholders without values
}
w.Header().Set("Content-Type", docx.ContentType)
response.File(w, r, inv.Number+".docx", time.Time{}, bytes.NewReader(out))
```

A table row or paragraph that uses `{{list.field}}` repeats once for each element
of the slice `list`. An element is a struct or a map with string keys. An empty
slice removes the row. One row can repeat over only one list. Templates are
trusted input; do not render templates that users upload.

### Spreadsheets

`xlsx.Write` and `xlsx.Serve` write a header row followed by unstyled data rows.
Pass product codes such as `"0077"` as strings to preserve leading zeros.
Strings beginning with `+` or `=` also stay text. Numbers, booleans and
`time.Time` retain their types, and `nil` produces an empty cell.

```go
rows := make([][]any, len(products))
for i, p := range products {
    rows[i] = []any{p.Code, p.Name, p.Stock}
}
err := xlsx.Serve(w, r, "inventory.xlsx", xlsx.Sheet{
    Name:   "Inventory",
    Header: []string{"Code", "Name", "Stock"},
    Rows:   rows,
})
```

`Serve` builds the workbook in memory first. If it fails, nothing has been sent,
so you can still return an error page.

### PDF from HTML

`pdf.New` finds the browser in `Config.ChromePath`, then `$CICADEL_CHROME_PATH`,
then the usual macOS application paths and `chrome-headless-shell`,
`google-chrome`, `chromium` and `chrome` on `PATH`. It returns
`pdf.ErrNoChrome` when there is none. Create one renderer at startup and close
it on shutdown. It starts the browser on first use and prints each document in
its own tab, so requests can render in parallel.

```go
renderer, err := pdf.New(pdf.Config{}) // NoSandbox: true only if Chrome must run as root
if err != nil {
    return err
}
defer renderer.Close()

// In a handler: render a component or template to HTML first.
out, err := renderer.Render(r.Context(), html, pdf.Options{
    Paper:           pdf.A4,
    Margins:         &pdf.Margins{Top: 0.5, Right: 0.5, Bottom: 0.5, Left: 0.5}, // inches
    PrintBackground: true,
    FooterTemplate:  `<div style="font-size:8px;margin:auto"><span class="pageNumber"></span></div>`,
    Timeout:         15 * time.Second,
})
if err != nil {
    return err
}
w.Header().Set("Content-Type", pdf.ContentType)
response.Inline(w, "invoice.pdf")
w.Write(out)
```

The browser fetches nothing by default. The HTML is served to the tab from
memory, scripts are off and every other request, including `file://` and
internal addresses, is refused. So values that users control cannot read files
or reach internal services. Inline the CSS and embed images and fonts as `data:`
URLs. To load assets from your own public static host or CDN, allow them with
`Options.AllowURL`. Chrome itself still refuses loopback and private-network
addresses from the document. Set `Options.JavaScript` only for trusted pages that need
scripts. In a container, install `chromium` or `chrome-headless-shell` and set
`CICADEL_CHROME_PATH`.

## Limits

- Source filesystems must not change while the application runs. Embedded files
  are the supported source. In v0.7, the [development proxy](foundation.md#development-rebuild-and-restart)
  serves live CSS and static edits at existing local URLs. The next Go build
  refreshes the embedded manifest and its hashes.
- Only `.css` files are rewritten. References built at runtime by scripts
  resolve to authored names, which are served with revalidation.
- Source maps and Brotli precompression are not generated; precompressed `.gz`
  variants are generated automatically for compressible assets and written by
  `collectstatic --compress`.
- To publish the bundled htmx runtime through `App.Static` (hashed URL, `.gz`,
  CDN support), register `cicadel.App{Name: "htmx", Static: htmx.Static()}` and
  render `htmx.ScriptFrom(r.Context())`; `htmx.Handler()` remains available for
  compatibility. See [interactive behavior](htmx.md).
