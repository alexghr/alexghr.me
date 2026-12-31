package web

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/alexghr/alexghr.me/internal/state"
)

type headMetadata struct {
	Canonical           string
	AppleTouchIconHref  string
	AppleTouchIconSizes string
	MetaNames           map[string]string
	MetaProps           map[string]string
	MetaCounts          map[string]int
}

var (
	tagRe  = regexp.MustCompile(`<(meta|link)\b[^>]*>`)
	attrRe = regexp.MustCompile(`([a-zA-Z_:][-a-zA-Z0-9_:.]*)="([^"]*)"`)
)

func parseHeadMetadata(t *testing.T, body string) headMetadata {
	t.Helper()

	start := strings.Index(body, "<head>")
	end := strings.Index(body, "</head>")
	if start == -1 || end == -1 || end <= start {
		t.Fatalf("response missing <head>...</head>:\n%s", body)
	}
	head := body[start:end]

	md := headMetadata{
		MetaNames:  make(map[string]string),
		MetaProps:  make(map[string]string),
		MetaCounts: make(map[string]int),
	}

	for _, match := range tagRe.FindAllStringSubmatch(head, -1) {
		tagName := match[1]
		attrs := make(map[string]string)
		for _, attr := range attrRe.FindAllStringSubmatch(match[0], -1) {
			attrs[attr[1]] = html.UnescapeString(attr[2])
		}

		switch tagName {
		case "link":
			switch attrs["rel"] {
			case "canonical":
				md.Canonical = attrs["href"]
			case "apple-touch-icon":
				md.AppleTouchIconHref = attrs["href"]
				md.AppleTouchIconSizes = attrs["sizes"]
			}
		case "meta":
			if name, ok := attrs["name"]; ok {
				md.MetaNames[name] = attrs["content"]
				md.MetaCounts["name:"+name]++
			}
			if prop, ok := attrs["property"]; ok {
				md.MetaProps[prop] = attrs["content"]
				md.MetaCounts["property:"+prop]++
			}
		}
	}

	return md
}

func setupHeadTestHandler(t *testing.T, publicURL string) (*state.Store, http.Handler) {
	t.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "head.sqlite3")
	store, err := state.Open(ctx, dbPath, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	draftPasswordHash, err := HashPassword([]byte("test"))
	if err != nil {
		t.Fatal(err)
	}

	h, err := NewHTTPHandler(store, logger, HandlerOptions{
		RateLimitBurst:  100,
		RateLimitRefill: 1,
		PublicURL:       publicURL,
		DraftPassword:   draftPasswordHash,
	})
	if err != nil {
		t.Fatal(err)
	}

	return store, h
}

func fetchHeadMetadata(t *testing.T, h http.Handler, target string) headMetadata {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s status = %d, want %d; body = %s", target, rec.Code, http.StatusOK, rec.Body.String())
	}

	return parseHeadMetadata(t, rec.Body.String())
}

func assertMetaProp(t *testing.T, md headMetadata, prop, want string) {
	t.Helper()
	got, ok := md.MetaProps[prop]
	if !ok {
		t.Errorf("missing <meta property=%q>, want %q", prop, want)
		return
	}
	if got != want {
		t.Errorf("<meta property=%q> = %q, want %q", prop, got, want)
	}
	if md.MetaCounts["property:"+prop] != 1 {
		t.Errorf("<meta property=%q> rendered %d times, want 1", prop, md.MetaCounts["property:"+prop])
	}
}

func assertNoMetaProp(t *testing.T, md headMetadata, prop string) {
	t.Helper()
	if got, ok := md.MetaProps[prop]; ok {
		t.Errorf("unexpected <meta property=%q content=%q>", prop, got)
	}
}

func TestHeadMetadataIndexAndBlog(t *testing.T) {
	ctx := context.Background()
	store, h := setupHeadTestHandler(t, "https://www.alexghr.me")

	published := state.PostStatusPublished
	for i := range pageSize + 1 {
		pub := time.Date(2026, time.January, 1+i, 10, 0, 0, 0, time.UTC)
		if _, err := store.AddPost(ctx, state.PostInit{
			PostMetadataInit: state.PostMetadataInit{
				Slug:        fmt.Sprintf("post-%d", i),
				Title:       fmt.Sprintf("Post %d", i),
				Status:      &published,
				PublishedAt: &pub,
			},
			Body:     "<p>body</p>",
			BodyType: state.PostBodyHtml,
		}); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("index", func(t *testing.T) {
		md := fetchHeadMetadata(t, h, "/")

		if md.Canonical != "https://www.alexghr.me/" {
			t.Errorf("canonical = %q, want %q", md.Canonical, "https://www.alexghr.me/")
		}
		if md.AppleTouchIconHref != "/apple-touch-icon.png" || md.AppleTouchIconSizes != "180x180" {
			t.Errorf("apple-touch-icon = (href=%q, sizes=%q), want (%q, %q)",
				md.AppleTouchIconHref, md.AppleTouchIconSizes, "/apple-touch-icon.png", "180x180")
		}
		if got := md.MetaNames["description"]; got == "" {
			t.Errorf("meta description is empty")
		}
		assertMetaProp(t, md, "og:site_name", "Alex Gherghisan")
		assertMetaProp(t, md, "og:type", "website")
		assertMetaProp(t, md, "og:title", "Alex Gherghisan")
		assertMetaProp(t, md, "og:url", "https://www.alexghr.me/")
		assertNoMetaProp(t, md, "article:published_time")
		assertNoMetaProp(t, md, "article:modified_time")
	})

	t.Run("blog page 1", func(t *testing.T) {
		md := fetchHeadMetadata(t, h, "/blog/")
		const wantDesc = "Posts by Alex Gherghisan."

		if md.Canonical != "https://www.alexghr.me/blog/" {
			t.Errorf("canonical = %q, want %q", md.Canonical, "https://www.alexghr.me/blog/")
		}
		if got := md.MetaNames["description"]; got != wantDesc {
			t.Errorf("meta description = %q, want %q", got, wantDesc)
		}
		assertMetaProp(t, md, "og:site_name", "Alex Gherghisan")
		assertMetaProp(t, md, "og:type", "website")
		assertMetaProp(t, md, "og:title", "Blog")
		assertMetaProp(t, md, "og:description", wantDesc)
		assertMetaProp(t, md, "og:url", "https://www.alexghr.me/blog/")
		assertNoMetaProp(t, md, "article:published_time")
		assertNoMetaProp(t, md, "article:modified_time")
	})

	t.Run("blog page 2", func(t *testing.T) {
		md := fetchHeadMetadata(t, h, "/blog/?page=2")

		if md.Canonical != "https://www.alexghr.me/blog/?page=2" {
			t.Errorf("canonical = %q, want %q", md.Canonical, "https://www.alexghr.me/blog/?page=2")
		}
		assertMetaProp(t, md, "og:url", "https://www.alexghr.me/blog/?page=2")
		assertMetaProp(t, md, "og:type", "website")
	})
}

func TestHeadMetadataPosts(t *testing.T) {
	ctx := context.Background()
	store, h := setupHeadTestHandler(t, "https://www.alexghr.me/")

	published := state.PostStatusPublished
	pubDate := time.Date(2026, time.January, 15, 8, 30, 0, 123456789, time.UTC)
	updDate := time.Date(2026, time.January, 17, 10, 45, 0, 0, time.UTC)
	sameDayUpd := time.Date(2026, time.January, 15, 12, 0, 0, 0, time.UTC)

	posts := []state.PostInit{
		{
			PostMetadataInit: state.PostMetadataInit{
				Slug:        "full-post",
				Title:       `Full "Post" & Notes`,
				Description: `Summary with "quotes" & <tags>.`,
				Status:      &published,
				PublishedAt: &pubDate,
				UpdatedAt:   &updDate,
			},
			Body:     "<p>body</p>",
			BodyType: state.PostBodyHtml,
		},
		{
			PostMetadataInit: state.PostMetadataInit{
				Slug:        "no-description-no-updated",
				Title:       "Minimal Post",
				Status:      &published,
				PublishedAt: &pubDate,
			},
			Body:     "<p>body</p>",
			BodyType: state.PostBodyHtml,
		},
		{
			PostMetadataInit: state.PostMetadataInit{
				Slug:        "same-day-edit",
				Title:       "Same Day Edit",
				Status:      &published,
				PublishedAt: &pubDate,
				UpdatedAt:   &sameDayUpd,
			},
			Body:     "<p>body</p>",
			BodyType: state.PostBodyHtml,
		},
		{
			PostMetadataInit: state.PostMetadataInit{
				Slug:   "no-dates",
				Title:  "Undated Post",
				Status: &published,
			},
			Body:     "<p>body</p>",
			BodyType: state.PostBodyHtml,
		},
		{
			PostMetadataInit: state.PostMetadataInit{
				Slug:   "100%",
				Title:  "Escaped Slug",
				Status: &published,
			},
			Body:     "<p>body</p>",
			BodyType: state.PostBodyHtml,
		},
	}

	for _, p := range posts {
		if _, err := store.AddPost(ctx, p); err != nil {
			t.Fatalf("AddPost(%q): %v", p.Slug, err)
		}
	}

	t.Run("with description and updated_at", func(t *testing.T) {
		md := fetchHeadMetadata(t, h, "/blog/full-post/")

		if md.Canonical != "https://www.alexghr.me/blog/full-post/" {
			t.Errorf("canonical = %q, want %q", md.Canonical, "https://www.alexghr.me/blog/full-post/")
		}
		if got, ok := md.MetaNames["description"]; !ok || got != `Summary with "quotes" & <tags>.` {
			t.Errorf("meta description = (%q, %v), want %q", got, ok, `Summary with "quotes" & <tags>.`)
		}
		assertMetaProp(t, md, "og:site_name", "Alex Gherghisan")
		assertMetaProp(t, md, "og:type", "article")
		assertMetaProp(t, md, "og:title", `Full "Post" & Notes`)
		assertMetaProp(t, md, "og:description", `Summary with "quotes" & <tags>.`)
		assertMetaProp(t, md, "og:url", "https://www.alexghr.me/blog/full-post/")
		assertMetaProp(t, md, "article:published_time", "2026-01-15T08:30:00Z")
		assertMetaProp(t, md, "article:modified_time", "2026-01-17T10:45:00Z")
	})

	t.Run("without description and without updated_at", func(t *testing.T) {
		md := fetchHeadMetadata(t, h, "/blog/no-description-no-updated/")

		if got, ok := md.MetaNames["description"]; ok {
			t.Errorf("unexpected <meta name=\"description\" content=%q> for post without description", got)
		}
		assertNoMetaProp(t, md, "og:description")
		assertNoMetaProp(t, md, "article:modified_time")

		assertMetaProp(t, md, "og:site_name", "Alex Gherghisan")
		assertMetaProp(t, md, "og:type", "article")
		assertMetaProp(t, md, "og:title", "Minimal Post")
		assertMetaProp(t, md, "og:url", "https://www.alexghr.me/blog/no-description-no-updated/")
		assertMetaProp(t, md, "article:published_time", "2026-01-15T08:30:00Z")
	})

	t.Run("updated within 24h grace period still emits modified_time", func(t *testing.T) {
		md := fetchHeadMetadata(t, h, "/blog/same-day-edit/")

		assertMetaProp(t, md, "article:published_time", "2026-01-15T08:30:00Z")
		assertMetaProp(t, md, "article:modified_time", "2026-01-15T12:00:00Z")
	})

	t.Run("without published_at or updated_at", func(t *testing.T) {
		md := fetchHeadMetadata(t, h, "/blog/no-dates/")

		assertNoMetaProp(t, md, "article:published_time")
		assertNoMetaProp(t, md, "article:modified_time")
	})

	t.Run("percent-escaped slug", func(t *testing.T) {
		md := fetchHeadMetadata(t, h, "/blog/100%25/")

		if md.Canonical != "https://www.alexghr.me/blog/100%25/" {
			t.Errorf("canonical = %q, want %q", md.Canonical, "https://www.alexghr.me/blog/100%25/")
		}
		assertMetaProp(t, md, "og:url", "https://www.alexghr.me/blog/100%25/")
	})
}

func TestAppleTouchIcon(t *testing.T) {
	ctx := context.Background()
	store, h := setupHeadTestHandler(t, "https://www.alexghr.me")

	var firstBody []byte
	for _, path := range []string{"/apple-touch-icon.png", "/apple-touch-icon-precomposed.png"} {
		t.Run("GET "+path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))

			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s status = %d, want %d", path, rec.Code, http.StatusOK)
			}
			if got := rec.Header().Get("Content-Type"); got != "image/png" {
				t.Errorf("Content-Type = %q, want %q", got, "image/png")
			}
			if got := rec.Header().Get("Cache-Control"); got != "public, max-age=600" {
				t.Errorf("Cache-Control = %q, want %q", got, "public, max-age=600")
			}

			cfg, err := png.DecodeConfig(bytes.NewReader(rec.Body.Bytes()))
			if err != nil {
				t.Fatalf("decode PNG from %s: %v", path, err)
			}
			if cfg.Width != 180 || cfg.Height != 180 {
				t.Errorf("PNG dimensions = %dx%d, want 180x180", cfg.Width, cfg.Height)
			}

			if firstBody == nil {
				firstBody = append([]byte(nil), rec.Body.Bytes()...)
			} else if !bytes.Equal(firstBody, rec.Body.Bytes()) {
				t.Errorf("%s body differs from /apple-touch-icon.png", path)
			}
		})

		t.Run("HEAD "+path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, path, nil))

			if rec.Code != http.StatusOK {
				t.Fatalf("HEAD %s status = %d, want %d", path, rec.Code, http.StatusOK)
			}
			if got := rec.Header().Get("Content-Type"); got != "image/png" {
				t.Errorf("Content-Type = %q, want %q", got, "image/png")
			}
			if rec.Body.Len() != 0 {
				t.Errorf("HEAD %s returned %d body bytes, want 0", path, rec.Body.Len())
			}
		})
	}

	views, err := store.ListViews(ctx, state.ListViewsFilter{
		Since: time.Now().Add(-time.Hour),
		Until: time.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 0 {
		t.Errorf("expected apple-touch-icon requests to be excluded from view tracking, got %d views: %+v", len(views), views)
	}
}
