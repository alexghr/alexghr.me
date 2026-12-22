package web

import (
	"context"
	"encoding/xml"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/alexghr/alexghr.me/internal/state"
)

func setupSitemapTestHandler(t *testing.T) (*state.Store, http.Handler) {
	t.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "sitemap.sqlite3")
	store, err := state.Open(ctx, dbPath, 1)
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
		PublicURL:       "https://www.alexghr.me/",
		DraftPassword:   draftPasswordHash,
	})
	if err != nil {
		t.Fatal(err)
	}

	return store, h
}

func fetchSitemap(t *testing.T, h http.Handler) sitemap {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /sitemap.xml status = %d, want %d; body = %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/xml; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want %q", ct, "application/xml; charset=utf-8")
	}

	var s sitemap
	if err := xml.Unmarshal(rec.Body.Bytes(), &s); err != nil {
		t.Fatalf("unmarshal sitemap XML: %v\nbody:\n%s", err, rec.Body.String())
	}
	return s
}

func TestSitemapEmptyBlog(t *testing.T) {
	_, h := setupSitemapTestHandler(t)
	s := fetchSitemap(t, h)

	homepageDate := time.Date(2026, time.October, 16, 0, 0, 0, 0, time.UTC)
	if len(s.Links) != 2 {
		t.Fatalf("got %d links, want 2: %+v", len(s.Links), s.Links)
	}

	if s.Links[0].Location != "https://www.alexghr.me/" {
		t.Errorf("links[0].Location = %q, want %q", s.Links[0].Location, "https://www.alexghr.me/")
	}
	if s.Links[0].LastModified == nil || !s.Links[0].LastModified.Equal(homepageDate) {
		t.Errorf("links[0].LastModified = %v, want %v", s.Links[0].LastModified, homepageDate)
	}

	if s.Links[1].Location != "https://www.alexghr.me/blog/" {
		t.Errorf("links[1].Location = %q, want %q", s.Links[1].Location, "https://www.alexghr.me/blog/")
	}
	if s.Links[1].LastModified != nil {
		t.Errorf("links[1].LastModified = %v, want nil for empty blog", s.Links[1].LastModified)
	}
}

func TestSitemapPosts(t *testing.T) {
	ctx := context.Background()
	store, h := setupSitemapTestHandler(t)

	published := state.PostStatusPublished
	draft := state.PostStatusDraft

	pubDate := time.Date(2025, time.December, 1, 12, 0, 0, 0, time.UTC)
	updDate := time.Date(2026, time.January, 15, 8, 30, 0, 0, time.UTC)

	posts := []state.PostInit{
		{
			PostMetadataInit: state.PostMetadataInit{
				Slug:        "published-only",
				Title:       "Published Only",
				Status:      &published,
				PublishedAt: &pubDate,
			},
			Body:     "<p>body</p>",
			BodyType: state.PostBodyHtml,
		},
		{
			PostMetadataInit: state.PostMetadataInit{
				Slug:        "updated-post",
				Title:       "Updated Post",
				Status:      &published,
				PublishedAt: &pubDate,
				UpdatedAt:   &updDate,
			},
			Body:     "<p>body</p>",
			BodyType: state.PostBodyHtml,
		},
		{
			PostMetadataInit: state.PostMetadataInit{
				Slug:   "no-dates",
				Title:  "No Dates",
				Status: &published,
			},
			Body:     "<p>body</p>",
			BodyType: state.PostBodyHtml,
		},
		{
			PostMetadataInit: state.PostMetadataInit{
				Slug:   "100%",
				Title:  "Percent",
				Status: &published,
			},
			Body:     "<p>body</p>",
			BodyType: state.PostBodyHtml,
		},
		{
			PostMetadataInit: state.PostMetadataInit{
				Slug:   "a/b",
				Title:  "Slash",
				Status: &published,
			},
			Body:     "<p>body</p>",
			BodyType: state.PostBodyHtml,
		},
		{
			PostMetadataInit: state.PostMetadataInit{
				Slug:   "draft-post",
				Title:  "Draft",
				Status: &draft,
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

	s := fetchSitemap(t, h)

	byLoc := make(map[string]*time.Time, len(s.Links))
	for _, l := range s.Links {
		byLoc[l.Location] = l.LastModified
	}

	homepageDate := time.Date(2026, time.October, 16, 0, 0, 0, 0, time.UTC)
	want := map[string]*time.Time{
		"https://www.alexghr.me/":                     &homepageDate,
		"https://www.alexghr.me/blog/":                &updDate,
		"https://www.alexghr.me/blog/published-only/": &pubDate,
		"https://www.alexghr.me/blog/updated-post/":   &updDate,
		"https://www.alexghr.me/blog/no-dates/":       nil,
		"https://www.alexghr.me/blog/100%25/":         nil,
		"https://www.alexghr.me/blog/a%2Fb/":          nil,
	}

	if len(s.Links) != len(want) {
		t.Fatalf("got %d links, want %d: %+v", len(s.Links), len(want), s.Links)
	}

	for loc, wantMod := range want {
		gotMod, ok := byLoc[loc]
		if !ok {
			t.Errorf("missing expected location %q (got %+v)", loc, s.Links)
			continue
		}
		if wantMod == nil {
			if gotMod != nil {
				t.Errorf("loc %q: got LastModified %v, want nil", loc, gotMod)
			}
		} else if gotMod == nil || !gotMod.Equal(*wantMod) {
			t.Errorf("loc %q: got LastModified %v, want %v", loc, gotMod, wantMod)
		}
	}
}
