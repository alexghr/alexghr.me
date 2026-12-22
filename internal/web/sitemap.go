package web

import (
	"context"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/alexghr/alexghr.me/internal/state"
)

type sitemap struct {
	XMLName xml.Name `xml:"http://www.sitemaps.org/schemas/sitemap/0.9 urlset"`
	Links   []link   `xml:"url"`
}

type link struct {
	Location     string     `xml:"loc"`
	LastModified *time.Time `xml:"lastmod,omitempty"`
}

func (h handler) serverSitemap(w http.ResponseWriter, r *http.Request) {
	s, err := generateSitemap(r.Context(), h.store, h.publicURL)
	if err != nil {
		h.requestLogger(r).ErrorContext(r.Context(), "error generating sitemap", "error", err)
		h.renderError(w, r, "internal server error", http.StatusInternalServerError)
		return
	}

	data, err := xml.Marshal(s)
	if err != nil {
		h.requestLogger(r).ErrorContext(r.Context(), "encode sitemap", "error", err)
		h.renderError(w, r, "internal server error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=1800")
	if _, err := w.Write(append([]byte(xml.Header), data...)); err != nil {
		h.requestLogger(r).ErrorContext(r.Context(), "write sitemap", "error", err)
	}
}

var homepageDate time.Time = time.Date(2026, time.December, 22, 10, 37, 0, 0, time.UTC)

func generateSitemap(ctx context.Context, store *state.Store, root *url.URL) (sitemap, error) {
	var s sitemap
	urls := []link{}

	appendLink := func(path string, lastMod *time.Time) {
		urls = append(urls, link{root.JoinPath(path).String(), lastMod})
	}

	appendLink("/", &homepageDate)

	var latestPostMod *time.Time
	offset := 0
	for {
		posts, err := store.ListPosts(ctx, state.ListPostsOptions{
			SortColumn: "created_at",
			Status:     state.PostStatusPublished,
			Limit:      50,
			Offset:     offset,
		})
		if err != nil {
			return s, fmt.Errorf("load posts: %w", err)
		}

		if len(posts) == 0 {
			break
		}

		for _, post := range posts {
			var postLastMod *time.Time
			if !post.UpdatedAt.IsZero() {
				t := post.UpdatedAt
				postLastMod = &t
			} else if !post.PublishedAt.IsZero() {
				t := post.PublishedAt
				postLastMod = &t
			}

			if postLastMod != nil && (latestPostMod == nil || postLastMod.After(*latestPostMod)) {
				t := *postLastMod
				latestPostMod = &t
			}

			appendLink("/blog/"+url.PathEscape(post.Slug)+"/", postLastMod)
		}

		offset += len(posts)
	}

	appendLink("/blog/", latestPostMod)

	s.Links = urls
	return s, nil
}
