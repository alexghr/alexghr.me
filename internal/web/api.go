package web

import (
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alexghr/alexghr.me/internal/state"
)

const minReadTimeMS = 3_000

func isExcludedReadPath(p string) bool {
	return p == "/admin" || strings.HasPrefix(p, "/admin/") ||
		p == "/draft" || strings.HasPrefix(p, "/draft/")
}

func isStaticReadPath(p string) bool {
	return p == "/" || p == "/blog/"
}

func parsePostPath(p string) (string, bool) {
	if !strings.HasPrefix(p, "/blog/") || !strings.HasSuffix(p, "/") {
		return "", false
	}
	rawSlug := strings.TrimSuffix(strings.TrimPrefix(p, "/blog/"), "/")
	if rawSlug == "" || strings.ContainsAny(rawSlug, "/?#\\") {
		return "", false
	}
	slug, err := url.PathUnescape(rawSlug)
	if err != nil || slug == "" || strings.ContainsAny(slug, "/?#\\") {
		return "", false
	}
	return slug, true
}

func (h handler) recordRead(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	logger := h.requestLogger(r)

	body, err := io.ReadAll(r.Body)
	if err != nil {
		logger.Warn("Error reading body", "error", err)
		h.renderError(w, r, "bad request", http.StatusBadRequest)
		return
	}

	var read struct {
		Path          string `json:"path"`
		Referrer      string `json:"referrer"`
		ReadTime      *int   `json:"readTime"`
		ScrollPercent *int   `json:"scrollPercent"`
		UTMSource     string `json:"utmSource"`
	}

	if err := json.Unmarshal(body, &read); err != nil {
		logger.Warn("Error unmarshaling read body", "error", err)
		h.renderError(w, r, "bad request", http.StatusBadRequest)
		return
	}

	if isExcludedReadPath(read.Path) {
		logger.Warn("Excluded page path in read body", "read_path", read.Path)
		h.renderError(w, r, "bad request", http.StatusBadRequest)
		return
	}

	var postSlug string
	if !isStaticReadPath(read.Path) {
		slug, ok := parsePostPath(read.Path)
		if !ok {
			logger.Warn("Invalid page path in read body", "read_path", read.Path)
			h.renderError(w, r, "bad request", http.StatusBadRequest)
			return
		}
		postSlug = slug
	}

	if read.ReadTime == nil || *read.ReadTime < minReadTimeMS {
		logger.Warn("Invalid read time in read body", "read_time", read.ReadTime)
		h.renderError(w, r, "bad request", http.StatusBadRequest)
		return
	}

	if read.ScrollPercent == nil || *read.ScrollPercent < 0 || *read.ScrollPercent > 100 {
		logger.Warn("Invalid scroll percent in read body", "scroll_percent", read.ScrollPercent)
		h.renderError(w, r, "bad request", http.StatusBadRequest)
		return
	}

	if postSlug != "" {
		status, err := h.store.GetPostStatus(r.Context(), postSlug)
		if errors.Is(err, sql.ErrNoRows) {
			logger.Warn("Unknown post path in read body", "read_path", read.Path)
			h.renderError(w, r, "bad request", http.StatusBadRequest)
			return
		}
		if err != nil {
			logger.Warn("Error checking post status", "error", err)
			h.renderError(w, r, "internal server error", http.StatusInternalServerError)
			return
		}
		if !status.Public() {
			logger.Warn("Unpublished post path in read body", "read_path", read.Path, "status", status)
			h.renderError(w, r, "bad request", http.StatusBadRequest)
			return
		}
	}

	readInit := state.ReadInit{
		ViewInit:      h.getViewData(r, read.Path, read.Referrer, read.UTMSource),
		ReadTime:      *read.ReadTime,
		ScrollPercent: *read.ScrollPercent,
	}

	_, err = h.store.InsertRead(r.Context(), readInit)
	if err != nil {
		logger.Warn("Error inserting read", "error", err)
		h.renderError(w, r, "internal server error", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(204)
}

func (h handler) notifyReload(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}

	id := r.URL.Query().Get("instance_id")

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")

	watchers := make([]*fileWatcher, 0, 2)
	dirs := []string{"internal/web/templates", "internal/web/static"}

	for _, dir := range dirs {
		watcher, err := newFileWatcher(dir)
		if err != nil {
			h.requestLogger(r).ErrorContext(r.Context(), "SSE create watcher", "dir", dir, "error", err)
			http.Error(w, "failed to setup watchers", http.StatusInternalServerError)
			return
		}

		watchers = append(watchers, watcher)
	}

	// Reconnect promptly after a development server restart.
	if _, err := io.WriteString(w, "retry: 200\n: connected\n\n"); err != nil {
		h.requestLogger(r).ErrorContext(r.Context(), "SSE", "method", r.Method, "path", r.URL.Path, "error", err)
		return
	}
	flusher.Flush()

	reload := func() error {
		msg := "event: reload\ndata: 1\n\n"
		if _, err := io.WriteString(w, msg); err != nil {
			return err
		}

		flusher.Flush()
		return nil
	}

	if id != "" && id != h.id {
		h.logger.Debug("Reloading because of instance ID mismatch", "client instance id", id, "server instance id", h.id)
		if err := reload(); err != nil {
			h.requestLogger(r).ErrorContext(r.Context(), "SSE", "method", r.Method, "path", r.URL.Path, "error", err)
			return
		}
	}

	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			changed := false
			for _, w := range watchers {
				res, err := w.poll()
				if err != nil {
					h.requestLogger(r).WarnContext(r.Context(), "SSE poll files", "error", err)
					continue
				}

				changed = changed || res
			}

			if changed {
				if err := reload(); err != nil {
					h.requestLogger(r).ErrorContext(r.Context(), "SSE", "method", r.Method, "path", r.URL.Path, "error", err)
					return
				}
			}
		case <-r.Context().Done():
			return
		}
	}
}

type fileState struct {
	mtime time.Time
}

type fileWatcher struct {
	dir   string
	files map[string]fileState
}

func newFileWatcher(dir string) (*fileWatcher, error) {
	w := &fileWatcher{dir: dir, files: make(map[string]fileState)}
	_, err := w.poll()
	if err != nil {
		return nil, err
	}
	return w, nil
}

func (w *fileWatcher) poll() (bool, error) {
	dirs := []string{w.dir}
	curr := make(map[string]fileState)

	for len(dirs) > 0 {
		dir := dirs[0]
		dirs = dirs[1:]

		entries, err := os.ReadDir(dir)
		if err != nil {
			return false, fmt.Errorf("open dir %s: %w", dir, err)
		}

		for _, entry := range entries {
			filename := filepath.Join(dir, entry.Name())
			if entry.IsDir() {
				dirs = append(dirs, filename)
				continue
			}

			stat, err := os.Stat(filename)
			if err != nil {
				return false, fmt.Errorf("stat file %s: %w", filename, err)
			}

			curr[filename] = fileState{mtime: stat.ModTime()}
		}
	}

	changed := !maps.Equal(curr, w.files)
	w.files = curr

	return changed, nil
}
