package web

import (
	"context"
	"crypto/rand"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/alexghr/alexghr.me/internal/state"
)

type requestIdKey struct{}
type requestData struct {
	logger *slog.Logger
	reqID  string
}

func (h handler) initContext(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqID := rand.Text()
		logger := h.logger.With("reqID", reqID, "method", r.Method, "path", r.URL.Path)

		data := &requestData{logger, reqID}

		r = r.WithContext(context.WithValue(r.Context(), requestIdKey{}, data))
		w.Header().Set("X-Request-ID", reqID)

		next.ServeHTTP(w, r)
	})
}

func (h handler) requestLogger(r *http.Request) *slog.Logger {
	if data, ok := r.Context().Value(requestIdKey{}).(*requestData); ok {
		return data.logger
	}
	return h.logger
}

func (h handler) requestID(r *http.Request) string {
	if data, ok := r.Context().Value(requestIdKey{}).(*requestData); ok {
		return data.reqID
	}
	return ""
}

func (h handler) accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isInterestingPage(r) {
			next.ServeHTTP(w, r)
			return
		}

		start := time.Now()
		response := &statusCaptureWriter{ResponseWriter: w}
		next.ServeHTTP(response, r)

		status := response.Status()
		requestLogger := h.requestLogger(r)
		requestLogger.InfoContext(r.Context(), "request",
			"status", status,
			"duration", time.Since(start),
		)
	})
}

func parseReferrerHostname(raw string) *string {
	u, err := url.Parse(raw)
	if err != nil {
		return nil
	}
	switch u.Scheme {
	case "http", "https", "android-app":
	default:
		return nil
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || len(host) > 255 {
		return nil
	}
	return &host
}

func hasControlChar(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func (h handler) getViewData(r *http.Request, path, referrer, utmSource string) state.ViewInit {
	reqID := h.requestID(r)

	// trusted header
	country := r.Header.Get("CF-IPCountry")
	if country == "XX" || country == "T1" || len(country) != 2 {
		country = ""
	}

	utmSource = strings.TrimSpace(utmSource)
	runes := []rune(utmSource)
	if len(runes) > 128 {
		utmSource = string(runes[:128])
	}
	if hasControlChar(utmSource) {
		utmSource = ""
	}

	return state.ViewInit{
		RequestID: reqID,
		UserAgent: optionalString(r.UserAgent()),
		Country:   optionalString(country),
		Path:      path,
		Referrer:  parseReferrerHostname(referrer),
		UTMSource: optionalString(utmSource),
	}
}

func (h handler) trackView(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isInterestingPage(r) || r.Method != http.MethodGet || isBot(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}

		logger := h.requestLogger(r)
		view, err := h.store.InsertView(r.Context(), h.getViewData(r, r.URL.Path, r.Referer(), r.URL.Query().Get("utm_source")))
		if err != nil {
			logger.WarnContext(r.Context(), "failed to insert page view", "error", err)
		}

		writer := &statusCaptureWriter{ResponseWriter: w}
		next.ServeHTTP(writer, r)

		if view != nil {
			// Allow a bounded update even if the client disconnected.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Second)
			defer cancel()
			if err := h.store.SetStatusCode(ctx, view.ID, writer.Status()); err != nil {
				logger.WarnContext(ctx, "failed to set page view status", "error", err)
			}
		}
	})
}

// behold.. The Internet
func isBot(path string) bool {
	path = strings.ToLower(path)
	if strings.Contains(path, ".php") {
		return true
	}
	for _, prefix := range []string{"/wp-admin", "/wp-content", "/wp-includes", "/cgi-bin", "/.git", "/.aws", "/.env"} {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}

func optionalString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func isInterestingPage(r *http.Request) bool {
	if slices.Contains([]string{
		"/rss.xml",
		"/feed",
		"/feed/",
		"/sitemap.xml",
		"/robots.txt",
		"/favicon.ico",
		"/apple-touch-icon.png",
		"/apple-touch-icon-precomposed.png",
	}, r.URL.Path) {
		return false
	}

	for _, prefix := range []string{"/static", "/asset", "/assets", "/api", "/admin", "/draft"} {
		if r.URL.Path == prefix || strings.HasPrefix(r.URL.Path, prefix+"/") {
			return false
		}
	}

	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	return slices.Index(parts, "assets") == -1
}

type statusCaptureWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusCaptureWriter) Status() int {
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}

func (w *statusCaptureWriter) WriteHeader(status int) {
	if w.status != 0 {
		return
	}

	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusCaptureWriter) Write(p []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	return w.ResponseWriter.Write(p)
}

func (w *statusCaptureWriter) Flush() {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	flusher, ok := w.ResponseWriter.(http.Flusher)
	if ok {
		flusher.Flush()
	}
}
