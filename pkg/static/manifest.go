package static

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// DefaultURL is the local URL prefix used when settings leave StaticURL empty.
const DefaultURL = "/static/"

// ManifestVersion versions the JSON written by Collect.
const ManifestVersion = 1

var sourceName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

// Source is one app-owned public asset tree. Files are published under
// <base>/<App>/<path>, so two apps can never claim the same public path.
type Source struct {
	App   string
	Files fs.FS
}

// File describes one published asset.
type File struct {
	App, Name, Hashed string
	Size              int64
	// GzipSize is the byte length of the precompressed gzip variant, or 0 when
	// the asset is not precompressed (already compressed format, too small, or
	// compression did not shrink the file).
	GzipSize int64
	Digest   string
}

type entry struct {
	File
	files                       fs.FS
	authoredPath, hashedPath    string
	contentType, etag, gzipETag string
	// data holds a stylesheet's rewritten content; nil serves the file as authored.
	data []byte
	// gzipData holds the precompressed gzip variant when strictly smaller than
	// the published bytes.
	gzipData []byte
}

// content returns the published bytes of e.
func (e *entry) content() ([]byte, error) {
	if e.data != nil {
		return e.data, nil
	}
	return fs.ReadFile(e.files, e.Name)
}

// Manifest maps app-owned static files to content-hashed public names. It is
// immutable after construction and safe for concurrent use. Source filesystems
// must not change while the manifest is in use; embed.FS is the canonical source.
type Manifest struct {
	base    string
	local   bool
	byName  map[string]*entry
	byPath  map[string]*entry
	ordered []*entry
}

// ParseURL validates a static URL prefix. Local prefixes are absolute paths
// served by the application. Absolute http(s) URLs point at an external origin
// (CDN or reverse proxy) that serves the output of Collect; the application does
// not serve them. Both forms must end in "/".
func ParseURL(raw string) (base string, local bool, err error) {
	if raw == "" {
		raw = DefaultURL
	}
	if !strings.HasSuffix(raw, "/") || strings.ContainsAny(raw, "\\?#{} \t\r\n") {
		return "", false, fmt.Errorf("static URL must end in / without query, fragment or whitespace")
	}
	if strings.HasPrefix(raw, "/") {
		trimmed := strings.TrimSuffix(raw, "/")
		if raw == "/" || strings.HasPrefix(raw, "//") || path.Clean(trimmed) != trimmed {
			return "", false, fmt.Errorf("static URL must be a clean local path other than /")
		}
		return raw, true, nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", false, fmt.Errorf("static URL must be a local path or an http(s) origin URL")
	}
	if parsed.Path != "/" {
		trimmed := strings.TrimSuffix(parsed.Path, "/")
		if path.Clean(trimmed) != trimmed {
			return "", false, fmt.Errorf("static URL path must be clean")
		}
	}
	return raw, false, nil
}

// NewManifest hashes every file from sources. Dot-prefixed files and
// directories are never published. A hashed name colliding with an authored
// file, duplicate apps and invalid app names are construction errors.
func NewManifest(baseURL string, sources []Source) (*Manifest, error) {
	base, local, err := ParseURL(baseURL)
	if err != nil {
		return nil, err
	}
	m := &Manifest{base: base, local: local, byName: map[string]*entry{}, byPath: map[string]*entry{}}
	for _, source := range sources {
		if !sourceName.MatchString(source.App) {
			return nil, fmt.Errorf("static app %q: invalid name", source.App)
		}
		if source.Files == nil {
			continue
		}
		for _, existing := range m.ordered {
			if existing.App == source.App {
				return nil, fmt.Errorf("static app %q: duplicate source", source.App)
			}
		}
		var added []*entry
		err := fs.WalkDir(source.Files, ".", func(name string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if name != "." && strings.HasPrefix(d.Name(), ".") {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				return nil
			}
			if !validAssetPath(name) {
				return fmt.Errorf("invalid asset path %q", name)
			}
			if !d.Type().IsRegular() {
				return fmt.Errorf("%s is not a regular file; symbolic links are not published", name)
			}
			e := &entry{File: File{App: source.App, Name: name}, files: source.Files, authoredPath: source.App + "/" + name}
			added = append(added, e)
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("static app %s: %w", source.App, err)
		}
		for _, e := range added {
			m.byName[e.authoredPath] = e
		}
		m.ordered = append(m.ordered, added...)
	}
	slices.SortFunc(m.ordered, func(a, b *entry) int { return strings.Compare(a.authoredPath, b.authoredPath) })
	if err := m.prepare(); err != nil {
		return nil, err
	}
	for _, e := range m.ordered {
		e.hashedPath = e.App + "/" + e.Hashed
		e.etag = `"` + e.Digest + `"`
		if e.GzipSize > 0 {
			e.gzipETag = `"` + e.Digest + `-gzip"`
		}
		if other, exists := m.byName[e.hashedPath]; exists && other != e {
			return nil, fmt.Errorf("static app %s: hashed name %s collides with authored file", e.App, e.Hashed)
		}
		m.byPath[e.authoredPath] = e
		m.byPath[e.hashedPath] = e
	}
	return m, nil
}

func (m *Manifest) prepare() error {
	// Parse independent stylesheets in parallel, then resolve references
	// after their targets have known hashes.
	styles := make(map[*entry]*stylesheet)
	var ordered []*entry
	for _, e := range m.ordered {
		if strings.EqualFold(path.Ext(e.Name), ".css") {
			styles[e] = &stylesheet{}
			ordered = append(ordered, e)
		}
	}
	workers := workerCount(len(m.ordered))
	compressors := make([]compressor, workers)
	_, err := runWorkers(len(m.ordered), workers, func(worker, i int) error {
		e := m.ordered[i]
		e.contentType = mime.TypeByExtension(path.Ext(e.Name))
		if !isCompressibleExt(e.Name) {
			return e.hashStream()
		}
		raw, err := e.content()
		if err != nil {
			return fmt.Errorf("static %s: %w", e.authoredPath, err)
		}
		if css := styles[e]; css != nil {
			css.data = raw
			css.matches = cssReference.FindAllSubmatchIndex(raw, -1)
			return nil
		}
		e.hashBytes(raw)
		return compressors[worker].compress(e, raw)
	})
	if err != nil || len(styles) == 0 {
		return err
	}
	// Keep unmodified CSS only until compression. Later reads must still
	// consult the source so Collect can detect changes.
	for _, e := range ordered {
		if err := m.rewriteStylesheet(e, styles); err != nil {
			return err
		}
	}
	_, err = runWorkers(len(ordered), min(workers, len(ordered)), func(worker, i int) error {
		e := ordered[i]
		return compressors[worker].compress(e, styles[e].data)
	})
	return err
}

func (e *entry) hashBytes(data []byte) {
	sum := sha256.Sum256(data)
	e.Digest = hex.EncodeToString(sum[:])
	e.Hashed = hashedName(e.Name, e.Digest)
	e.Size = int64(len(data))
	if e.contentType == "" {
		e.contentType = http.DetectContentType(data)
	}
}

// Stream large binary assets, retaining only the prefix needed for sniffing.
func (e *entry) hashStream() error {
	f, err := e.files.Open(e.Name)
	if err != nil {
		return fmt.Errorf("static %s: %w", e.authoredPath, err)
	}
	defer f.Close()
	h := sha256.New()
	if e.contentType == "" {
		var prefix [512]byte
		n, err := io.ReadFull(f, prefix[:])
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return fmt.Errorf("static %s: %w", e.authoredPath, err)
		}
		e.contentType = http.DetectContentType(prefix[:n])
		h.Write(prefix[:n])
		e.Size = int64(n)
	}
	n, err := io.Copy(h, f)
	if err != nil {
		return fmt.Errorf("static %s: %w", e.authoredPath, err)
	}
	e.Size += n
	e.Digest = hex.EncodeToString(h.Sum(nil))
	e.Hashed = hashedName(e.Name, e.Digest)
	return nil
}

func hashedName(name, digest string) string {
	dir, file := path.Split(name)
	ext := path.Ext(file)
	if ext == file {
		ext = ""
	}
	return dir + strings.TrimSuffix(file, ext) + "." + digest[:12] + ext
}

// Base returns the validated URL prefix.
func (m *Manifest) Base() string { return m.base }

// Local reports whether the application serves this prefix itself.
func (m *Manifest) Local() bool { return m.local }

// Empty reports whether no app published static files.
func (m *Manifest) Empty() bool { return m == nil || len(m.ordered) == 0 }

// Files lists published assets in deterministic order.
func (m *Manifest) Files() []File {
	if m == nil {
		return nil
	}
	out := make([]File, len(m.ordered))
	for i, e := range m.ordered {
		out[i] = e.File
	}
	return out
}

// Find returns published assets matching query in deterministic order. An empty
// query returns every published asset. An exact "app/path" match returns only
// that file; otherwise Find matches case-insensitively against "app/path".
func (m *Manifest) Find(query string) []File {
	if m == nil {
		return nil
	}
	query = strings.TrimSpace(strings.TrimPrefix(query, "/"))
	if query == "" {
		return m.Files()
	}
	if exact, ok := m.byName[query]; ok {
		return []File{exact.File}
	}
	needle := strings.ToLower(query)
	var out []File
	for _, e := range m.ordered {
		full := e.authoredPath
		if strings.Contains(strings.ToLower(full), needle) || strings.Contains(strings.ToLower(e.Hashed), needle) {
			out = append(out, e.File)
		}
	}
	return out
}

const minPrecompressBytes = 256

func isCompressibleExt(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".css", ".js", ".mjs", ".svg", ".json", ".xml", ".txt", ".html", ".htm", ".wasm", ".map", ".csv", ".ico":
		return true
	default:
		return false
	}
}

// Each worker reuses its own writer. Keep level 9 for byte compatibility
// with immutable .gz sidecars already present in collection directories.
type compressor struct {
	buf bytes.Buffer
	gz  *gzip.Writer
}

func (c *compressor) compress(e *entry, raw []byte) error {
	if len(raw) < minPrecompressBytes {
		return nil
	}
	c.buf.Reset()
	if c.gz == nil {
		var err error
		c.gz, err = gzip.NewWriterLevel(&c.buf, gzip.BestCompression)
		if err != nil {
			return err
		}
	} else {
		c.gz.Reset(&c.buf)
	}
	if _, err := c.gz.Write(raw); err != nil {
		return err
	}
	if err := c.gz.Close(); err != nil {
		return err
	}
	if c.buf.Len() < len(raw) {
		// Collect and explicitly mounted handlers also use CDN manifests.
		// Retain only the compressed bytes, never the writer's spare capacity.
		e.gzipData = bytes.Clone(c.buf.Bytes())
		e.GzipSize = int64(len(e.gzipData))
	}
	return nil
}

// acceptsGzip parses RFC 9110 Accept-Encoding q-values for gzip.
func acceptsGzip(header string) bool {
	if header == "" {
		return false
	}
	var gzipQ, starQ float64 = -1, -1
	for part := range strings.SplitSeq(header, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		coding, params, _ := strings.Cut(part, ";")
		coding = strings.TrimSpace(coding)
		q := 1.0
		valid := true
		for param := range strings.SplitSeq(params, ";") {
			param = strings.TrimSpace(param)
			if len(param) >= 2 && (param[0] == 'q' || param[0] == 'Q') && param[1] == '=' {
				parsed, err := strconv.ParseFloat(strings.TrimSpace(param[2:]), 64)
				if err != nil || parsed < 0 || parsed > 1 {
					valid = false
					break
				}
				q = parsed
			}
		}
		if !valid {
			continue
		}
		switch {
		case strings.EqualFold(coding, "gzip"):
			if q > gzipQ {
				gzipQ = q
			}
		case coding == "*":
			if q > starQ {
				starQ = q
			}
		}
	}
	if gzipQ >= 0 {
		return gzipQ > 0
	}
	return starQ > 0
}

// URL returns the cache-busting public URL for an app-owned file.
func (m *Manifest) URL(app, name string) (string, error) {
	if m == nil {
		return "", fmt.Errorf("static %s/%s: no static manifest", app, name)
	}
	e, ok := m.byName[app+"/"+name]
	if !ok {
		return "", fmt.Errorf("static %s/%s: file not published", app, name)
	}
	return m.base + e.hashedPath, nil
}

// Handler serves request paths relative to the static prefix ("<app>/<file>").
// Mount it with the prefix stripped. Hashed names are immutable for a year;
// authored names revalidate with a strong content ETag. Only GET and HEAD are
// allowed, directories are never listed, and unknown paths return 404.
func (m *Manifest) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/")
		var e *entry
		if m != nil {
			e = m.byPath[name]
		}
		if e == nil {
			http.NotFound(w, r)
			return
		}
		if name == e.hashedPath {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if len(e.gzipData) > 0 {
			w.Header().Add("Vary", "Accept-Encoding")
			if r.Header.Get("Range") == "" && acceptsGzip(r.Header.Get("Accept-Encoding")) {
				w.Header().Set("Content-Type", e.contentType)
				w.Header().Set("Content-Encoding", "gzip")
				w.Header().Set("Etag", e.gzipETag)
				// With no ranges, modification time or ETag conditions, the
				// entire encoded body can be written without a copy buffer.
				if r.Header.Get("If-Match") == "" && r.Header.Get("If-None-Match") == "" {
					w.Header().Set("Accept-Ranges", "bytes")
					w.WriteHeader(http.StatusOK)
					if r.Method == http.MethodGet {
						_, _ = w.Write(e.gzipData)
					}
					return
				}
				http.ServeContent(w, r, e.Name, time.Time{}, bytes.NewReader(e.gzipData))
				return
			}
		}
		var content io.ReadSeeker
		if e.data != nil {
			content = bytes.NewReader(e.data)
		} else {
			reader := &assetReader{entry: e}
			defer reader.close()
			if r.Header.Get("If-None-Match") != "" {
				content = reader
			} else {
				// Preserve the file's native transfer optimizations.
				if err := reader.open(); err != nil {
					http.Error(w, "Static file unavailable", http.StatusInternalServerError)
					return
				}
				content = reader.reader
			}
		}
		w.Header().Set("Etag", e.etag)
		// A failed If-Match must return 412 before ServeContent sets a type.
		if _, set := w.Header()["Content-Type"]; !set && r.Header.Get("If-Match") == "" {
			w.Header().Set("Content-Type", e.contentType)
		}
		http.ServeContent(w, r, e.Name, time.Time{}, content)
	})
}

// ServeContent evaluates preconditions before its first seek or read. Defer
// opening even non-seekable sources until then, leaving weak tags, lists,
// wildcards, If-Match precedence and 304 header cleanup to net/http.
type assetReader struct {
	entry  *entry
	file   fs.File
	reader io.ReadSeeker
}

func (r *assetReader) open() error {
	if r.reader != nil {
		return nil
	}
	f, err := r.entry.files.Open(r.entry.Name)
	if err != nil {
		return err
	}
	r.file = f
	if seeker, ok := f.(io.ReadSeeker); ok {
		r.reader = seeker
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(f, r.entry.Size+1))
	if err != nil {
		return err
	}
	if int64(len(data)) != r.entry.Size {
		return errors.New("static file size changed")
	}
	r.reader = bytes.NewReader(data)
	return nil
}

func (r *assetReader) Read(p []byte) (int, error) {
	if err := r.open(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

func (r *assetReader) Seek(offset int64, whence int) (int64, error) {
	if err := r.open(); err != nil {
		return 0, err
	}
	return r.reader.Seek(offset, whence)
}

func (r *assetReader) close() {
	if r.file != nil {
		r.file.Close()
	}
}

type contextKey struct{}

// WithManifest makes m available to request handlers through URL. Applications
// install their manifest on every request automatically.
func WithManifest(ctx context.Context, m *Manifest) context.Context {
	return context.WithValue(ctx, contextKey{}, m)
}

// FromContext returns the request's manifest, if any.
func FromContext(ctx context.Context) (*Manifest, bool) {
	m, ok := ctx.Value(contextKey{}).(*Manifest)
	return m, ok && m != nil
}

// URL resolves an app-owned file through the request's manifest. Resolve URLs
// in handlers and pass them to components as typed props.
func URL(ctx context.Context, app, name string) (string, error) {
	m, ok := FromContext(ctx)
	if !ok {
		return "", fmt.Errorf("static %s/%s: no static manifest in context", app, name)
	}
	return m.URL(app, name)
}

type manifestJSON struct {
	Version int               `json:"version"`
	Files   map[string]string `json:"files"`
}

// CollectOptions configures Manifest.CollectWithOptions.
type CollectOptions struct {
	// Compress writes precompressed ".gz" sidecar files alongside every
	// compressible hashed and authored asset for static web servers and CDNs.
	Compress bool
}

// Collect writes every authored and hashed file plus manifest.json into dir,
// for upload to a CDN or reverse proxy. Existing authored names are replaced,
// earlier hashed names are retained for rolling deployments, and an existing
// hashed file with different content is an error. Writes are atomic per file.
func (m *Manifest) Collect(ctx context.Context, dir string) (int, error) {
	return m.CollectWithOptions(ctx, dir, CollectOptions{})
}

// CollectWithOptions collects static assets like Collect, optionally writing
// precompressed ".gz" sidecars when opts.Compress is true. Matching files
// are left in place. On failure the count is the successful prefix in Files
// order. Other in-flight writes may finish, but the manifest is published
// only after all assets succeed.
func (m *Manifest) CollectWithOptions(ctx context.Context, dir string, opts CollectOptions) (int, error) {
	if dir == "" {
		return 0, errors.New("collect destination is required")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	files := make(map[string]string, len(m.ordered))
	workers := workerCount(len(m.ordered))
	for _, e := range m.ordered {
		files[e.authoredPath] = e.hashedPath
		// An authored .gz file can overlap another file's sidecar.
		// Preserve the original write order for these unusual trees.
		if opts.Compress && e.GzipSize > 0 && (m.byPath[e.authoredPath+".gz"] != nil || m.byPath[e.hashedPath+".gz"] != nil) {
			workers = 1
		}
	}
	buffers := make([]collectBuffers, workers)
	count, err := runWorkers(len(m.ordered), workers, func(worker, i int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return m.ordered[i].collect(root, opts, &buffers[worker])
	})
	if err != nil {
		return count, err
	}
	data, err := json.MarshalIndent(manifestJSON{Version: ManifestVersion, Files: files}, "", "  ")
	if err != nil {
		return count, err
	}
	data = append(data, '\n')
	return count, collectFile(root, "manifest.json", data, false, make([]byte, min(len(data), 32<<10)))
}

// Reuse one source buffer and a bounded comparison buffer per worker.
type collectBuffers struct {
	source  bytes.Buffer
	compare [32 << 10]byte
}

func (e *entry) collect(root *os.Root, opts CollectOptions, buffers *collectBuffers) error {
	data := e.data
	if data == nil {
		// Revalidate mutable sources even on warm runs. Rewritten CSS is
		// already owned by the immutable manifest.
		f, err := e.files.Open(e.Name)
		if err != nil {
			return fmt.Errorf("static %s: %w", e.authoredPath, err)
		}
		buffers.source.Reset()
		_, err = buffers.source.ReadFrom(io.LimitReader(f, e.Size+1))
		f.Close()
		if err != nil {
			return fmt.Errorf("static %s: %w", e.authoredPath, err)
		}
		data = buffers.source.Bytes()
		if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != e.Digest {
			return fmt.Errorf("static %s changed after the manifest was built", e.authoredPath)
		}
	}
	scratch := buffers.compare[:]
	if err := collectFile(root, e.hashedPath, data, true, scratch); err != nil {
		return err
	}
	if err := collectFile(root, e.authoredPath, data, false, scratch); err != nil {
		return err
	}
	if opts.Compress && len(e.gzipData) > 0 {
		if err := collectFile(root, e.hashedPath+".gz", e.gzipData, true, scratch); err != nil {
			return err
		}
		return collectFile(root, e.authoredPath+".gz", e.gzipData, false, scratch)
	}
	return nil
}

// Size and timestamps cannot prove equality. Compare in bounded chunks so
// same-size corruption is detected without allocating a second asset.
func collectFile(root *os.Root, name string, data []byte, immutable bool, scratch []byte) error {
	path := filepath.FromSlash(name)
	info, err := root.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return writeAtomic(root, name, data)
	}
	if err != nil {
		return err
	}
	if info.Mode().IsRegular() && info.Size() == int64(len(data)) {
		same, err := sameContent(root, path, data, scratch)
		if err != nil && immutable {
			return err
		}
		if same {
			return nil
		}
	}
	if immutable {
		return fmt.Errorf("collected %s exists with different content", name)
	}
	return writeAtomic(root, name, data)
}

func sameContent(root *os.Root, path string, data, scratch []byte) (bool, error) {
	f, err := root.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	for len(data) > 0 {
		chunk := scratch[:min(len(scratch), len(data))]
		if _, err := io.ReadFull(f, chunk); err != nil {
			return false, err
		}
		if !bytes.Equal(chunk, data[:len(chunk)]) {
			return false, nil
		}
		data = data[len(chunk):]
	}
	return true, nil
}

func writeAtomic(root *os.Root, name string, data []byte) error {
	name = filepath.FromSlash(name)
	if dir := filepath.Dir(name); dir != "." {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	temp := filepath.Join(filepath.Dir(name), ".tmp-cicadel-"+rand.Text())
	f, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		_ = root.Remove(temp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = root.Remove(temp)
		return err
	}
	if err := root.Rename(temp, name); err != nil {
		_ = root.Remove(temp)
		return err
	}
	return nil
}
