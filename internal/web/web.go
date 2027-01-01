package web

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/alexghr/alexghr.me/internal/state"
)

type handler struct {
	templates *templates
	logger    *slog.Logger
	id        string
	store     *state.Store
	debug     bool
	publicURL *url.URL
	archives  *archiveCache
}

type model struct {
	InstanceID   string
	Debug        bool
	CurrentPage  string
	CanonicalURL string
	TrackReads   bool
}

const recentPostsLimit = 3

type indexModel struct {
	model
	RecentPosts []state.PostMetadata
}

type HandlerOptions struct {
	Debug           bool
	RateLimitBurst  uint64
	RateLimitRefill float64
	AdminPassword   string
	DraftPassword   string
	PublicURL       string
}

func NewHTTPHandler(store *state.Store, logger *slog.Logger, options HandlerOptions) (http.Handler, error) {
	staticFS, err := newStaticFS(options.Debug)
	if err != nil {
		return nil, fmt.Errorf("static file server: %w", err)
	}
	static := http.FileServerFS(staticFS)

	templates, err := newTemplates(options.Debug)
	if err != nil {
		return nil, fmt.Errorf("templates: %w", err)
	}

	if logger == nil {
		logger = slog.Default()
	}

	publicURL, err := url.Parse(options.PublicURL)
	if err != nil {
		return nil, fmt.Errorf("public URL %s: %w", options.PublicURL, err)
	}

	id := strconv.FormatUint(rand.Uint64(), 16)

	archives := new(archiveCache)
	archives.cache = make(map[string]*zip.Reader)
	h := handler{
		id:        id,
		store:     store,
		templates: templates,
		archives:  archives,
		debug:     options.Debug,
		publicURL: publicURL,
		logger:    logger,
	}

	if !options.Debug {
		static = cache(static, 600*time.Second)
	}

	rateLimit := newLeakyBucket(logger,
		float64(options.RateLimitBurst), options.RateLimitRefill)

	adminPasswordBytes, err := decodePassword(options.AdminPassword)
	if err != nil {
		return nil, fmt.Errorf("decode admin password: %w", err)
	}

	draftPasswordBytes, err := decodePassword(options.DraftPassword)
	if err != nil {
		return nil, fmt.Errorf("decode draft password: %w", err)
	}

	appleTouchIcon := serveStaticFile(staticFS, "apple-touch-icon.png", "image/png", options.Debug)

	mux := http.NewServeMux()
	mux.Handle("/static/", http.StripPrefix("/static/", static))
	mux.Handle("GET /favicon.ico", serveStaticFile(staticFS, "favicon.ico", "image/x-icon", options.Debug))
	mux.Handle("GET /apple-touch-icon.png", appleTouchIcon)
	mux.Handle("GET /apple-touch-icon-precomposed.png", appleTouchIcon)

	mux.HandleFunc("GET /{$}", h.serveIndex)
	mux.HandleFunc("GET /blog", redirectWithTrailingSlash)
	mux.HandleFunc("GET /blog/{$}", h.servePosts)

	mux.HandleFunc("GET /blog/{slug}", redirectWithTrailingSlash)
	mux.Handle("GET /blog/{slug}/{$}", h.servePost(true))
	mux.Handle("GET /blog/{slug}/assets/{path...}", h.servePostAsset(true))

	mux.Handle("GET /draft/blog/{slug}", basicAuth(http.HandlerFunc(redirectWithTrailingSlash), "draft", "", draftPasswordBytes))
	mux.Handle("GET /draft/blog/{slug}/{$}", basicAuth(h.servePost(false), "draft", "", draftPasswordBytes))
	mux.Handle("GET /draft/blog/{slug}/assets/{path...}", basicAuth(h.servePostAsset(false), "draft", "", draftPasswordBytes))

	mux.HandleFunc("GET /robots.txt", h.serveRobots)
	mux.HandleFunc("GET /asset/{hash}/{path...}", h.serveAsset)

	mux.HandleFunc("GET /sitemap.xml", h.serverSitemap)
	mux.HandleFunc("GET /feed", h.serveFeed)
	mux.Handle("GET /feed/{$}", http.RedirectHandler("/feed", http.StatusPermanentRedirect))
	mux.Handle("GET /rss.xml", http.RedirectHandler("/feed", http.StatusPermanentRedirect))

	if options.Debug {
		mux.HandleFunc("GET /api/reload", h.notifyReload)
	}

	mux.Handle("POST /api/read", http.NewCrossOriginProtection().Handler(http.HandlerFunc(h.recordRead)))

	admin := basicAuth(adminHandler(h), "admin", "admin", adminPasswordBytes)
	mux.Handle("/admin/", http.StripPrefix("/admin", admin))

	mux.HandleFunc("/{redirect...}", h.redirect)

	var result http.Handler = h.initContext(rateLimit.wrap(h.accessLog(h.trackView((compress(mux))))))
	if !options.Debug {
		// Development uses inline JavaScript and a reload script.
		result = securityHeaders(result)
	}
	return result, nil
}

func serveStaticFile(staticFS fs.FS, name, contentType string, debug bool) http.Handler {
	var fileHandler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := fs.ReadFile(staticFS, name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", contentType)
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
	})
	if !debug {
		fileHandler = cache(fileHandler, 600*time.Second)
	}
	return fileHandler
}

func redirectWithTrailingSlash(w http.ResponseWriter, r *http.Request) {
	target := url.URL{
		Path:     r.URL.Path + "/",
		RawQuery: r.URL.RawQuery,
	}

	if r.URL.RawPath != "" {
		target.RawPath = r.URL.RawPath + "/"
	}

	http.Redirect(w, r, target.String(), http.StatusPermanentRedirect)
}

func (h handler) serveIndex(w http.ResponseWriter, r *http.Request) {
	logger := h.requestLogger(r)

	posts, err := h.store.ListPosts(r.Context(), state.ListPostsOptions{
		Status: state.PostStatusPublished,
		Limit:  recentPostsLimit,
	})
	if err != nil {
		logger.ErrorContext(r.Context(), "list recent posts", "error", err)
		h.renderError(w, r, "internal server error", http.StatusInternalServerError)
		return
	}

	m := indexModel{
		model: model{
			InstanceID:   h.id,
			Debug:        h.debug,
			CurrentPage:  "home",
			CanonicalURL: h.publicURL.JoinPath("/").String(),
			TrackReads:   true,
		},
		RecentPosts: posts,
	}

	h.renderPage(w, r, "index", m)
}

func (h handler) renderPage(w http.ResponseWriter, r *http.Request, name string, data any) {
	logger := h.requestLogger(r)

	var page bytes.Buffer
	t, err := h.templates.get(name)
	if err == nil {
		err = t.ExecuteTemplate(&page, "base", data)
	}

	if err != nil {
		logger.ErrorContext(r.Context(), "render page", "template", name, "error", err)
		h.renderError(w, r, "internal server error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if _, err := page.WriteTo(w); err != nil {
		h.requestLogger(r).ErrorContext(r.Context(), "write page", "template", name, "error", err)
	}
}

func (h handler) serveRobots(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-type", "text/plain; charset=utf-8")
	io.WriteString(w, fmt.Sprintf(`User-agent: *
Sitemap: %s
Disallow: /api/
Disallow: /admin
`, h.publicURL.JoinPath("/sitemap.xml").String()))
}

func (h handler) redirect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	redir, err := h.store.GetRedirect(r.Context(), r.URL.Path)
	if errors.Is(err, sql.ErrNoRows) {
		h.renderNotFound(w, r)
		return
	}

	if err != nil {
		h.renderError(w, r, "internal server error", http.StatusInternalServerError)
		return
	}

	if !redir.Active {
		h.renderNotFound(w, r)
		return
	}

	to, err := url.Parse(redir.ToURL)
	if err != nil {
		h.renderNotFound(w, r)
		return
	}

	if to.Path == r.URL.Path {
		h.renderNotFound(w, r)
		return
	}

	if to.RawQuery == "" {
		to.RawQuery = r.URL.RawQuery
	} else if r.URL.RawQuery != "" {
		query := r.URL.Query()
		maps.Copy(query, to.Query())
		to.RawQuery = query.Encode()
	}

	code := http.StatusTemporaryRedirect
	if redir.Permanent {
		code = http.StatusPermanentRedirect
	}

	http.Redirect(w, r, to.String(), code)
}

func (h handler) renderError(w http.ResponseWriter, _ *http.Request, err string, code int) {
	http.Error(w, err, code)
}

func (h handler) renderNotFound(w http.ResponseWriter, r *http.Request) {
	http.NotFound(w, r)
}

//go:embed static
var embeddedStaticFS embed.FS

func newStaticFS(debug bool) (fs.FS, error) {
	if debug {
		root, err := os.OpenRoot("internal/web/static")
		if err != nil {
			return nil, fmt.Errorf("open local static/: %w", err)
		}

		return root.FS(), nil
	}

	files, err := fs.Sub(embeddedStaticFS, "static")
	if err != nil {
		return nil, fmt.Errorf("open embedded static/: %w", err)
	}

	return files, nil
}

//go:embed templates
var embeddedTemplateFS embed.FS

type templates struct {
	fs    fs.FS
	cache map[string]*template.Template
	mu    sync.Mutex
}

func newTemplates(debug bool) (*templates, error) {
	if debug {
		root, err := os.OpenRoot("internal/web/templates")
		if err != nil {
			return nil, fmt.Errorf("open local templates: %w", err)
		}

		return &templates{fs: root.FS(), cache: nil}, nil
	}

	fs, err := fs.Sub(embeddedTemplateFS, "templates")
	if err != nil {
		return nil, err
	}

	return &templates{
		fs:    fs,
		cache: make(map[string]*template.Template),
	}, nil
}

func (t *templates) get(name string) (*template.Template, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.cache != nil {
		tmpl, found := t.cache[name]
		if found {
			return tmpl, nil
		}
	}

	// Load shared defaults first so each page can override them.
	tmpl, err := template.ParseFS(t.fs, "base.html", name+".html")
	if err != nil {
		return nil, fmt.Errorf("parse template %s: %w", name, err)
	}

	if t.cache != nil {
		t.cache[name] = tmpl
	}

	return tmpl, nil
}
