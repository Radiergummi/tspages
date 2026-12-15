package serve

import (
	_ "embed"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"math/rand/v2"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"tspages/internal/auth"
	"tspages/internal/storage"
	"tspages/internal/web"
)

//go:embed templates/404.gohtml
var default404HTML []byte

//go:embed templates/placeholder.gohtml
var placeholderTmplStr string

//go:embed templates/dirlist.gohtml
var dirlistTmplStr string

var placeholderTmpl = template.Must(template.New("placeholder").Parse(placeholderTmplStr))
var dirlistTmpl = template.Must(template.New("dirlist").Parse(dirlistTmplStr))

var (
	devModeFlag atomic.Bool
	devTmplDir  string // set once before server starts, read-only after
)

// EnableDevMode activates development mode: serve templates are re-parsed
// from disk on every request. Must be called before the HTTP server starts.
func EnableDevMode(tmplDir string) {
	devTmplDir = tmplDir
	devModeFlag.Store(true)
}

func devTemplate(name, embedded string) *template.Template {
	if devModeFlag.Load() {
		p := filepath.Join(devTmplDir, name+".gohtml")
		b, err := os.ReadFile(p)
		if err != nil {
			slog.Error("dev template read failed", "component", "serve", "path", p, "err", err)
			return template.Must(template.New(name).Parse(embedded))
		}
		t, err := template.New(name).Parse(string(b))
		if err != nil {
			slog.Error("dev template parse failed", "component", "serve", "path", p, "err", err)
			return template.Must(template.New(name).Parse(embedded))
		}
		return t
	}
	return nil
}

type Handler struct {
	store     *storage.Store
	site      string
	dnsSuffix string
	defaults  storage.SiteConfig
	public    atomic.Bool

	mu      sync.Mutex // serializes resolve and InvalidateConfig
	current atomic.Pointer[deployment]
}

// deployment is a snapshot of a site's active deployment, built by resolve().
// Apart from the hint cache it is never modified, and a request uses one
// snapshot throughout, so a concurrent activation can't mix the state of two
// deployments into one response.
type deployment struct {
	id         string // empty when the site has no active deployment
	root       string // resolved content root (no symlinks)
	cfg        storage.SiteConfig
	files      map[string]struct{} // nil when the file index is unavailable
	dirs       map[string]struct{} // inferred from file paths
	headerPats []string            // pre-sorted header patterns from cfg
	notFound   []byte              // custom 404 page content (nil = use default)

	hintsMu sync.Mutex
	hints   map[string][]string
}

// isUnderRoot reports whether path is equal to root or a child of it.
func isUnderRoot(path, root string) bool {
	return path == root || strings.HasPrefix(path, root+string(os.PathSeparator))
}

// fileExists reports whether filePath exists as a regular file, using the
// in-memory index when available and falling back to os.Stat otherwise.
func (d *deployment) fileExists(filePath, fullPath string) bool {
	if d.files != nil {
		_, ok := d.files[filePath]
		return ok
	}
	_, err := os.Stat(fullPath)
	return err == nil
}

func NewHandler(store *storage.Store, site, dnsSuffix string, defaults storage.SiteConfig) *Handler {
	return &Handler{store: store, site: site, dnsSuffix: dnsSuffix, defaults: defaults}
}

// SetPublic marks this handler as serving a public (Funnel) site.
// When public, anonymous requests bypass the CanView check.
func (h *Handler) SetPublic(b bool) { h.public.Store(b) }

// resolve returns the current deployment snapshot, loading it on first call
// or after InvalidateConfig. All filesystem lookups (Readlink, EvalSymlinks on
// the site root, ReadDeploymentConfig) happen here and are cached until the
// next invalidation. The snapshot's id is empty if there is no deployment.
func (h *Handler) resolve() *deployment {
	if d := h.current.Load(); d != nil {
		return d
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if d := h.current.Load(); d != nil {
		return d
	}
	d := h.load()
	h.current.Store(d)
	return d
}

func (h *Handler) load() *deployment {
	none := &deployment{cfg: storage.SiteConfig{}.Merge(h.defaults)}

	id, err := h.store.CurrentDeployment(h.site)
	if err != nil {
		return none
	}

	root := h.store.SiteRoot(h.site)
	rr, err := filepath.EvalSymlinks(root)
	if err != nil {
		slog.Error("resolving site root", "component", "serve", "site", h.site, "err", err)
		return none
	}

	deployCfg, err := h.store.ReadDeploymentConfig(h.site, id)
	if err != nil {
		slog.Error("reading deployment config", "component", "serve", "site", h.site, "deployment", id, "err", err)
	}
	siteCfg, err := h.store.ReadSiteConfig(h.site)
	if err != nil {
		slog.Error("reading site config", "component", "serve", "site", h.site, "err", err)
	}
	d := &deployment{id: id, root: rr, cfg: deployCfg.Merge(siteCfg).Merge(h.defaults)}

	if files, err := h.store.ReadFileIndex(h.site, id); err == nil {
		m := make(map[string]struct{}, len(files))
		dirs := make(map[string]struct{})
		for _, f := range files {
			m[f.Path] = struct{}{}
			dir := filepath.Dir(f.Path)
			for dir != "." && dir != "" {
				if _, ok := dirs[dir]; ok {
					break
				}
				dirs[dir] = struct{}{}
				dir = filepath.Dir(dir)
			}
		}
		d.files = m
		d.dirs = dirs
	}

	// Pre-sort header patterns so applyHeaders avoids per-request allocation + sort.
	if len(d.cfg.Headers) > 0 {
		pats := make([]string, 0, len(d.cfg.Headers))
		for p := range d.cfg.Headers {
			pats = append(pats, p)
		}
		sort.Strings(pats)
		d.headerPats = pats
	}

	// Cache custom 404 body so serve404 avoids per-request os.ReadFile.
	notFoundPage := d.cfg.NotFoundPage
	if notFoundPage == "" {
		notFoundPage = "404.html"
	}
	if d.files == nil || d.fileExists(notFoundPage, "") {
		if body, err := os.ReadFile(filepath.Join(rr, notFoundPage)); err == nil {
			d.notFound = body
		}
	}

	return d
}

// InvalidateConfig clears the cached deployment state so the next request
// re-reads the deployment ID, content root, and config from disk.
// Called by the multihost manager after a deployment is activated.
func (h *Handler) InvalidateConfig() {
	// Taking mu waits for an in-flight resolve, so it can't store a
	// snapshot of the old deployment after this invalidation.
	h.mu.Lock()
	h.current.Store(nil)
	h.mu.Unlock()
}

// Config returns the current merged SiteConfig. Safe to call from other goroutines.
func (h *Handler) Config() storage.SiteConfig {
	return h.resolve().cfg
}

// AnalyticsEnabled reports whether analytics recording is enabled for the
// current deployment's merged config. Safe to call from other goroutines.
func (h *Handler) AnalyticsEnabled() bool {
	cfg := storage.SiteConfig{}.Merge(h.defaults)
	if d := h.current.Load(); d != nil {
		cfg = d.cfg
	}
	if cfg.Analytics == nil {
		return true
	}
	return *cfg.Analytics
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	caps := auth.CapsFromContext(r.Context())
	if !h.public.Load() && !auth.CanView(caps, h.site) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	d := h.resolve()
	if d.id == "" {
		h.servePlaceholder(w)
		return
	}

	// Fast-path 304: if the client's ETag matches a known file in the
	// current deployment, return 304 without any disk I/O.
	if inm := r.Header.Get("If-None-Match"); inm != "" && d.files != nil {
		if tag, ok := strings.CutPrefix(inm, `"`); ok {
			if tag, ok = strings.CutSuffix(tag, `"`); ok {
				// Strip encoding suffix added for compressed variants
				// (e.g. "id:path-br" → "id:path").
				for _, s := range []string{"-br", "-gzip"} {
					tag = strings.TrimSuffix(tag, s)
				}
				if id, fp, ok := strings.Cut(tag, ":"); ok {
					if id == d.id {
						if _, exists := d.files[fp]; exists {
							w.Header().Set("ETag", inm)
							w.Header().Set("Cache-Control", defaultCacheControl(fp))
							if ct := mime.TypeByExtension(filepath.Ext(fp)); isCompressible(ct) {
								w.Header().Set("Vary", "Accept-Encoding")
							}
							w.WriteHeader(http.StatusNotModified)
							return
						}
					}
				}
			}
		}
	}

	// Check redirects before file resolution (first match wins).
	if target, status, ok := h.checkRedirects(r.URL.Path, d.cfg); ok {
		http.Redirect(w, r, target, status)
		return
	}

	// Trailing slash normalization (before file resolution).
	if target, ok := checkTrailingSlash(r.URL.Path, d.cfg.TrailingSlash); ok {
		http.Redirect(w, r, web.LocalPath(target), http.StatusMovedPermanently)
		return
	}

	cleanURLs := d.cfg.HTMLExtensions == nil || !*d.cfg.HTMLExtensions

	// Canonical redirect: strip .html/.htm extension when clean URLs are on.
	if cleanURLs {
		if target, ok := cleanURLRedirect(r.URL.Path); ok {
			http.Redirect(w, r, web.LocalPath(target), http.StatusMovedPermanently)
			return
		}
	}

	indexPage := d.cfg.IndexPage
	if indexPage == "" {
		indexPage = "index.html"
	}

	filePath := filepath.Clean(r.PathValue("path"))
	if filePath == "" || filePath == "." {
		filePath = "."
	}
	if strings.Contains(filePath, "..") {
		http.NotFound(w, r)
		return
	}

	fullPath := filepath.Join(d.root, filePath)
	if !isUnderRoot(fullPath, d.root) {
		http.NotFound(w, r)
		return
	}

	var isFile, isDir bool
	switch {
	case filePath == ".":
		// Root is always a directory; the index file check happens in the
		// isDir branch below, same as any other directory.
		isDir = true
	case d.files != nil:
		_, isFile = d.files[filePath]
		if !isFile {
			_, isDir = d.dirs[filePath]
		}
	default:
		if info, err := os.Stat(fullPath); err == nil {
			isDir = info.IsDir()
			isFile = !isDir
		}
	}

	if !isFile && !isDir {
		// Clean URL fallback: try path + ".html" before SPA/404.
		if cleanURLs {
			htmlFilePath := filePath + ".html"
			if d.fileExists(htmlFilePath, fullPath+".html") {
				htmlPath := fullPath + ".html"
				h.sendEarlyHints(w, d, htmlFilePath, htmlPath)
				w.Header().Set("Cache-Control", defaultCacheControl(htmlFilePath))
				h.applyHeaders(w, d, htmlFilePath)
				w.Header().Set("ETag", `"`+d.id+":"+htmlFilePath+`"`)
				h.serveFileCompressed(w, r, d, htmlFilePath, htmlPath)
				return
			}
		}
		// SPA fallback or 404
		if d.cfg.SPARouting != nil && *d.cfg.SPARouting {
			h.serveSPAFallback(w, r, d, indexPage)
			return
		}
		h.serve404(w, d)
		return
	}

	// If the path is a directory, try to serve its index file or a listing.
	if isDir {
		indexFilePath := filepath.Join(filePath, indexPage)
		dirIndexPath := filepath.Join(fullPath, indexPage)
		if d.fileExists(indexFilePath, dirIndexPath) {
			h.sendEarlyHints(w, d, indexFilePath, dirIndexPath)
			w.Header().Set("Cache-Control", defaultCacheControl(indexFilePath))
			h.applyHeaders(w, d, indexFilePath)
			w.Header().Set("ETag", `"`+d.id+":"+indexFilePath+`"`)
			h.serveFileCompressed(w, r, d, indexFilePath, dirIndexPath)
			return
		}
		// No index file — try directory listing
		if d.cfg.DirectoryListing != nil && *d.cfg.DirectoryListing {
			h.serveDirectoryListing(w, fullPath, r.URL.Path)
			return
		}
		// No index, no listing — SPA fallback or 404
		if d.cfg.SPARouting != nil && *d.cfg.SPARouting {
			h.serveSPAFallback(w, r, d, indexPage)
			return
		}
		h.serve404(w, d)
		return
	}

	// Send early hints for HTML files before setting final response headers.
	h.sendEarlyHints(w, d, filePath, fullPath)
	// Set default Cache-Control before user headers so [headers] config can override.
	w.Header().Set("Cache-Control", defaultCacheControl(filePath))
	h.applyHeaders(w, d, filePath)
	// Deployments are immutable, so deploymentID:filePath is a stable ETag.
	// http.ServeFile checks If-None-Match and returns 304 when it matches.
	w.Header().Set("ETag", `"`+d.id+":"+filePath+`"`)
	h.serveFileCompressed(w, r, d, filePath, fullPath)
}

func (h *Handler) serveSPAFallback(w http.ResponseWriter, r *http.Request, d *deployment, indexPage string) {
	indexPath := filepath.Join(d.root, indexPage)
	if !d.fileExists(indexPage, indexPath) {
		h.serveDefault404(w)
		return
	}
	h.sendEarlyHints(w, d, indexPage, indexPath)
	w.Header().Set("Cache-Control", defaultCacheControl(indexPage))
	h.applyHeaders(w, d, indexPage)
	w.Header().Set("ETag", `"`+d.id+":"+indexPage+`"`)
	h.serveFileCompressed(w, r, d, indexPage, indexPath)
}

func (h *Handler) applyHeaders(w http.ResponseWriter, d *deployment, reqPath string) {
	// headerPats is pre-sorted in load() so that more specific
	// patterns (longer, no wildcard) are applied after less specific ones.
	for _, pattern := range d.headerPats {
		if matchHeaderPath(pattern, "/"+reqPath) {
			for name, value := range d.cfg.Headers[pattern] {
				w.Header().Set(name, value)
			}
		}
	}
}

// defaultCacheControl returns a Cache-Control header value based on the
// file path. HTML is always revalidated (ETags provide fast 304s). Assets
// with content hashes in their filenames are cached immutably. Everything
// else gets a moderate 1-hour cache.
func defaultCacheControl(filePath string) string {
	ext := strings.ToLower(path.Ext(filePath))
	switch ext {
	case ".html", ".htm":
		return "public, no-cache, stale-while-revalidate=60"
	default:
		if hasContentHash(filePath) {
			return "public, max-age=31536000, immutable"
		}
		return "public, max-age=3600, stale-while-revalidate=120"
	}
}

// hasContentHash reports whether the filename contains a content hash,
// indicating it can be cached immutably. It looks for segments of 8+
// alphanumeric characters (containing both letters and digits) after
// the first segment of the basename. Matches patterns like
// "main.a1b2c3d4.js" or "index-BdH3bPq2.css".
func hasContentHash(name string) bool {
	base := path.Base(name)
	ext := path.Ext(base)
	if ext == "" {
		return false
	}
	stem := base[:len(base)-len(ext)]
	start := 0
	for i := 0; i <= len(stem); i++ {
		if i == len(stem) || stem[i] == '.' || stem[i] == '-' {
			if start > 0 { // skip the first segment (the actual name)
				seg := stem[start:i]
				if len(seg) >= 8 && isMixedAlphanumeric(seg) {
					return true
				}
			}
			start = i + 1
		}
	}
	return false
}

func isMixedAlphanumeric(s string) bool {
	var hasLetter, hasDigit bool
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
			hasLetter = true
		case c >= '0' && c <= '9':
			hasDigit = true
		default:
			return false
		}
	}
	return hasLetter && hasDigit
}

// serveFileCompressed serves a file, preferring a precompressed variant on
// disk (.br, .gz) before falling back to on-the-fly compression.
// filePath is the deployment-relative path (for cache existence checks);
// fullPath is the absolute filesystem path.
// Priority: precompressed .br > precompressed .gz > on-the-fly br > on-the-fly gzip.
func (h *Handler) serveFileCompressed(w http.ResponseWriter, r *http.Request, d *deployment, filePath, fullPath string) {
	// Set Vary unconditionally for compressible types so caches know the
	// response can differ by encoding, even when served uncompressed.
	if ct := mime.TypeByExtension(filepath.Ext(fullPath)); isCompressible(ct) {
		w.Header().Set("Vary", "Accept-Encoding")
	}

	br := acceptsBrotli(r)
	gz := acceptsGzip(r)

	// Prefer precompressed files (higher compression quality than on-the-fly).
	if br && d.fileExists(filePath+".br", fullPath+".br") {
		if servePrecompressed(w, r, fullPath, ".br", "br") {
			return
		}
	}
	if gz && d.fileExists(filePath+".gz", fullPath+".gz") {
		if servePrecompressed(w, r, fullPath, ".gz", "gzip") {
			return
		}
	}

	// Fall back to on-the-fly compression.
	if br || gz {
		encoding := "gzip"
		if br {
			encoding = "br"
		}
		cw := &compressWriter{ResponseWriter: w, encoding: encoding}
		defer cw.Close() //nolint:errcheck // best-effort flush on response end
		serveFileContent(cw, r, fullPath)
		return
	}

	serveFileContent(w, r, fullPath)
}

// serveFileContent opens a file and serves it with http.ServeContent.
// Unlike http.ServeFile, it does not perform internal redirects, so
// caller-set headers (ETag, Cache-Control) are never leaked into a
// redirect response.
func serveFileContent(w http.ResponseWriter, r *http.Request, name string) {
	f, err := os.Open(name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			http.NotFound(w, r)
			return
		}
		// Likely FD exhaustion; ask client to retry after a random backoff.
		w.Header().Set("Retry-After", strconv.Itoa(rand.IntN(4)+2)) //nolint:gosec // G404: jitter for Retry-After, not security-sensitive
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	// Set Content-Type from extension; suppress Go's content sniffing for
	// unknown types by setting the header map entry to nil.
	if ct := mime.TypeByExtension(filepath.Ext(name)); ct != "" {
		w.Header().Set("Content-Type", ct)
	} else {
		w.Header()["Content-Type"] = nil
	}
	http.ServeContent(w, r, "", stat.ModTime(), f)
}

// servePrecompressed tries to serve a precompressed variant of origPath
// (e.g. style.css.br for style.css). Returns true if the file existed
// and was served.
func servePrecompressed(w http.ResponseWriter, r *http.Request, origPath, ext, encoding string) bool {
	compPath := origPath + ext
	f, err := os.Open(compPath)
	if err != nil {
		return false
	}
	defer f.Close()

	stat, err := f.Stat()
	if err != nil {
		return false
	}

	if ct := mime.TypeByExtension(filepath.Ext(origPath)); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("Content-Encoding", encoding)
	// http.ServeContent omits Content-Length when Content-Encoding is set;
	// set it explicitly for non-range requests so clients can show progress.
	if r.Header.Get("Range") == "" {
		w.Header().Set("Content-Length", strconv.FormatInt(stat.Size(), 10))
	}
	w.Header().Set("Vary", "Accept-Encoding")

	// Differentiate ETags per encoding (RFC 9110 §8.8.3.3).
	if etag := w.Header().Get("ETag"); etag != "" {
		w.Header().Set("ETag", strings.TrimSuffix(etag, `"`)+"-"+encoding+`"`)
	}

	http.ServeContent(w, r, "", stat.ModTime(), f)
	return true
}

// matchHeaderPath matches a request path against a header pattern.
// Patterns: "/*" matches all, "/dir/*" matches paths under /dir/,
// "/*.ext" matches files with that extension anywhere.
func matchHeaderPath(pattern, reqPath string) bool {
	if pattern == "/*" {
		return true
	}
	// "/*.ext" — match file extension anywhere
	if strings.HasPrefix(pattern, "/*.") {
		ext := pattern[2:] // e.g., ".css"
		return strings.HasSuffix(reqPath, ext)
	}
	// "/dir/*" — prefix match
	if strings.HasSuffix(pattern, "/*") {
		prefix := strings.TrimSuffix(pattern, "*")
		return strings.HasPrefix(reqPath, prefix)
	}
	// Exact match
	return pattern == reqPath
}

// matchRedirect checks if pathSegs matches a redirect rule's From pattern.
// Returns the substituted target URL and true if matched, or ("", false).
// Patterns: "/exact", "/blog/:slug" (named param), "/docs/*" (splat).
func matchRedirect(rule storage.RedirectRule, pathSegs []string) (string, bool) {
	fromSegs := strings.Split(rule.From, "/")

	var params map[string]string

	for i, seg := range fromSegs {
		if seg == "*" {
			// Splat: capture everything remaining
			if params == nil {
				params = make(map[string]string)
			}
			params["*"] = strings.Join(pathSegs[i:], "/")
			break
		}
		if i >= len(pathSegs) {
			return "", false
		}
		if strings.HasPrefix(seg, ":") {
			if params == nil {
				params = make(map[string]string)
			}
			params[seg[1:]] = pathSegs[i]
		} else if seg != pathSegs[i] {
			return "", false
		}
	}

	// If no splat, segment counts must match exactly
	if !strings.Contains(rule.From, "*") && len(fromSegs) != len(pathSegs) {
		return "", false
	}

	if params == nil {
		return rule.To, true
	}

	// Substitute params into target by rebuilding segment-by-segment
	// to avoid double-substitution when captured values contain ":name".
	toSegs := strings.Split(rule.To, "/")
	for i, seg := range toSegs {
		if seg == "*" {
			toSegs[i] = params["*"]
		} else if strings.HasPrefix(seg, ":") {
			if v, ok := params[seg[1:]]; ok {
				toSegs[i] = v
			}
		}
	}
	target := strings.Join(toSegs, "/")
	// A captured value can start with a slash; unless the rule itself names
	// another host, keep the target from turning into a protocol-relative URL.
	if !namesHost(rule.To) {
		target = web.LocalPath(target)
	}
	return target, true
}

// namesHost reports whether a redirect target, as written in the site config,
// is an absolute ("https://...") or protocol-relative ("//...") URL.
func namesHost(to string) bool {
	if strings.HasPrefix(to, "//") {
		return true
	}
	u, err := url.Parse(to)
	return err == nil && u.Scheme != ""
}

func (h *Handler) checkRedirects(reqPath string, cfg storage.SiteConfig) (string, int, bool) {
	if len(cfg.Redirects) == 0 {
		return "", 0, false
	}
	pathSegs := strings.Split(reqPath, "/")
	for _, rule := range cfg.Redirects {
		if target, ok := matchRedirect(rule, pathSegs); ok {
			status := rule.Status
			if status == 0 {
				status = 301
			}
			return target, status, true
		}
	}
	return "", 0, false
}

type dirlistEntry struct {
	Name    string
	Href    string
	IsDir   bool
	Size    string
	Type    string // icon/filter category: folder, image, code, document, archive, media, file
	ModTime string // formatted modification time
	ModISO  string // ISO 8601 for <time datetime>
}

type breadcrumb struct {
	Name string
	Href string
}

const maxDirEntries = 10_000

func (h *Handler) serveDirectoryListing(w http.ResponseWriter, dirPath, reqPath string) {
	entries, err := os.ReadDir(dirPath)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if len(entries) > maxDirEntries {
		entries = entries[:maxDirEntries]
	}

	// Sort: directories first, then files, alphabetical within each group.
	sort.Slice(entries, func(i, j int) bool {
		di, dj := entries[i].IsDir(), entries[j].IsDir()
		if di != dj {
			return di
		}
		return entries[i].Name() < entries[j].Name()
	})

	if !strings.HasSuffix(reqPath, "/") {
		reqPath += "/"
	}

	now := time.Now()
	typeCounts := make(map[string]int)
	var items []dirlistEntry
	for _, e := range entries {
		name := e.Name()
		href := reqPath + name
		size := ""
		modTime := ""
		modISO := ""
		var ftype string
		if e.IsDir() {
			ftype = "folder"
		} else {
			ftype = fileType(strings.ToLower(filepath.Ext(name)))
		}
		if info, err := e.Info(); err == nil {
			if !e.IsDir() {
				size = formatBytes(info.Size())
			}
			modTime = relativeTime(now, info.ModTime())
			modISO = info.ModTime().UTC().Format(time.RFC3339)
		}
		typeCounts[ftype]++
		items = append(items, dirlistEntry{
			Name:    name,
			Href:    href,
			IsDir:   e.IsDir(),
			Size:    size,
			Type:    ftype,
			ModTime: modTime,
			ModISO:  modISO,
		})
	}

	t := dirlistTmpl
	if dt := devTemplate("dirlist", dirlistTmplStr); dt != nil {
		t = dt
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = t.Execute(w, struct {
		Site        string
		Path        string
		Breadcrumbs []breadcrumb
		Entries     []dirlistEntry
		TypeCounts  map[string]int
	}{h.site, reqPath, buildBreadcrumbs(reqPath), items, typeCounts})
}

func formatBytes(b int64) string {
	const (
		kB = 1024
		mB = 1024 * kB
		gB = 1024 * mB
	)
	switch {
	case b >= gB:
		return fmt.Sprintf("%.1f GB", float64(b)/float64(gB))
	case b >= mB:
		return fmt.Sprintf("%.1f MB", float64(b)/float64(mB))
	case b >= kB:
		return fmt.Sprintf("%.1f KB", float64(b)/float64(kB))
	default:
		return fmt.Sprintf("%d B", b)
	}
}

var fileTypeMap = map[string]string{
	// image
	".png": "image", ".jpg": "image", ".jpeg": "image", ".gif": "image",
	".svg": "image", ".webp": "image", ".ico": "image", ".bmp": "image",
	// code
	".go": "code", ".js": "code", ".ts": "code", ".py": "code",
	".rs": "code", ".rb": "code", ".java": "code", ".c": "code",
	".h": "code", ".cpp": "code", ".css": "code", ".html": "code",
	".json": "code", ".toml": "code", ".yaml": "code", ".yml": "code",
	".xml": "code", ".md": "code", ".sh": "code", ".sql": "code",
	".jsx": "code", ".tsx": "code", ".vue": "code", ".svelte": "code",
	// document
	".pdf": "document", ".doc": "document", ".docx": "document",
	".xls": "document", ".xlsx": "document", ".ppt": "document",
	".pptx": "document", ".txt": "document", ".csv": "document", ".rtf": "document",
	// archive
	".zip": "archive", ".tar": "archive", ".gz": "archive", ".xz": "archive",
	".bz2": "archive", ".7z": "archive", ".rar": "archive", ".tgz": "archive",
	// media
	".mp3": "media", ".mp4": "media", ".wav": "media", ".mov": "media",
	".avi": "media", ".mkv": "media", ".flac": "media", ".ogg": "media", ".webm": "media",
}

func fileType(ext string) string {
	if t, ok := fileTypeMap[ext]; ok {
		return t
	}
	return "file"
}

func relativeTime(now, t time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case d < 7*24*time.Hour:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	default:
		return t.Format("Jan 2, 2006")
	}
}

func buildBreadcrumbs(reqPath string) []breadcrumb {
	trimmed := strings.Trim(reqPath, "/")
	if trimmed == "" {
		return nil
	}
	parts := strings.Split(trimmed, "/")
	crumbs := make([]breadcrumb, len(parts))
	for i, p := range parts {
		crumbs[i] = breadcrumb{
			Name: p,
			Href: "/" + strings.Join(parts[:i+1], "/") + "/",
		}
	}
	return crumbs
}

// checkTrailingSlash returns a redirect target if the request path needs
// trailing-slash normalization. mode is "add", "remove", or "" (disabled).
// Paths with file extensions and the root "/" are never redirected.
func checkTrailingSlash(reqPath, mode string) (string, bool) {
	if mode == "" || reqPath == "/" {
		return "", false
	}
	if mode == "add" {
		if !strings.HasSuffix(reqPath, "/") && path.Ext(reqPath) == "" {
			return reqPath + "/", true
		}
	}
	if mode == "remove" {
		if strings.HasSuffix(reqPath, "/") {
			return strings.TrimSuffix(reqPath, "/"), true
		}
	}
	return "", false
}

// cleanURLRedirect returns a redirect target if the request path has a .html or
// .htm extension that should be stripped for clean URLs. Index files are not
// redirected (they're served at their directory path already).
func cleanURLRedirect(reqPath string) (string, bool) {
	ext := strings.ToLower(path.Ext(reqPath))
	if ext != ".html" && ext != ".htm" {
		return "", false
	}
	base := path.Base(reqPath)
	baseLower := strings.ToLower(base)
	if baseLower == "index.html" || baseLower == "index.htm" {
		return "", false
	}
	return strings.TrimSuffix(reqPath, path.Ext(reqPath)), true
}

func (h *Handler) serve404(w http.ResponseWriter, d *deployment) {
	if d.notFound != nil {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "public, no-cache, stale-while-revalidate=60")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write(d.notFound)
		return
	}
	h.serveDefault404(w)
}

func (h *Handler) serveDefault404(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write(default404HTML)
}

func (h *Handler) servePlaceholder(w http.ResponseWriter) {
	controlPlane := "the control plane"
	if h.dnsSuffix != "" {
		controlPlane = fmt.Sprintf("https://pages.%s", h.dnsSuffix)
	}
	t := placeholderTmpl
	if dt := devTemplate("placeholder", placeholderTmplStr); dt != nil {
		t = dt
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = t.Execute(w, struct {
		Site         string
		ControlPlane string
	}{h.site, controlPlane})
}
