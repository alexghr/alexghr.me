package state

import (
	"context"
	"database/sql"
	"math"
	"path/filepath"
	"testing"
	"time"
)

func TestInsertRead(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "reads.sqlite3")

	rw, err := Open(ctx, dbPath, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rw.Close() })

	if err := rw.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	t.Run("table omits query and fragment columns", func(t *testing.T) {
		rows, err := rw.db.QueryContext(ctx, `PRAGMA table_info(reads)`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()

		for rows.Next() {
			var (
				cid     int
				name    string
				colType string
				notNull int
				dflt    sql.NullString
				pk      int
			)
			if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
				t.Fatal(err)
			}
			if name == "query" || name == "fragment" {
				t.Errorf("reads table unexpectedly contains %q column", name)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("persists all fields with country", func(t *testing.T) {
		input := ReadInit{
			ViewInit: ViewInit{
				RequestID: "req-1",
				Path:      "/blog/hello/",
				UserAgent: strPtr("Mozilla/5.0"),
				Referrer:  strPtr("news.ycombinator.com"),
				Country:   strPtr("GB"),
			},
			ReadTime:      12500,
			ScrollPercent: 75,
		}

		got, err := rw.InsertRead(ctx, input)
		if err != nil {
			t.Fatalf("InsertRead: %v", err)
		}
		if got.ID <= 0 {
			t.Fatalf("ID = %d, want > 0", got.ID)
		}

		var (
			requestID, path, createdAt   string
			userAgent, referrer, country sql.NullString
			readTime, scrollPercent      int
		)
		err = rw.db.QueryRowContext(ctx,
			`SELECT request_id, path, user_agent, referrer, country, read_time_ms, scroll_percent, created_at
			FROM reads WHERE id = ?`, got.ID,
		).Scan(&requestID, &path, &userAgent, &referrer, &country, &readTime, &scrollPercent, &createdAt)
		if err != nil {
			t.Fatalf("query inserted read: %v", err)
		}

		if requestID != input.RequestID || path != input.Path {
			t.Errorf("got (%q, %q), want (%q, %q)", requestID, path, input.RequestID, input.Path)
		}
		if !userAgent.Valid || userAgent.String != *input.UserAgent {
			t.Errorf("user_agent = %+v, want %q", userAgent, *input.UserAgent)
		}
		if !referrer.Valid || referrer.String != *input.Referrer {
			t.Errorf("referrer = %+v, want %q", referrer, *input.Referrer)
		}
		if !country.Valid || country.String != *input.Country {
			t.Errorf("country = %+v, want %q", country, *input.Country)
		}
		if readTime != input.ReadTime || scrollPercent != input.ScrollPercent {
			t.Errorf("metrics = (%d, %d), want (%d, %d)", readTime, scrollPercent, input.ReadTime, input.ScrollPercent)
		}
		if _, err := time.Parse(time.RFC3339, createdAt); err != nil {
			t.Errorf("created_at = %q, want RFC3339 timestamp: %v", createdAt, err)
		}
	})

	t.Run("round-trips without country or optional metadata", func(t *testing.T) {
		got, err := rw.InsertRead(ctx, ReadInit{
			ViewInit: ViewInit{
				RequestID: "req-2",
				Path:      "/blog/minimal/",
				UserAgent: strPtr("Mozilla/5.0"),
				Referrer:  strPtr("example.com"),
				Country:   nil,
			},
			ReadTime:      5000,
			ScrollPercent: 100,
		})
		if err != nil {
			t.Fatalf("InsertRead: %v", err)
		}

		var (
			userAgent, referrer, country sql.NullString
			readTime, scrollPercent      int
		)
		err = rw.db.QueryRowContext(ctx,
			`SELECT user_agent, referrer, country, read_time_ms, scroll_percent FROM reads WHERE id = ?`, got.ID,
		).Scan(&userAgent, &referrer, &country, &readTime, &scrollPercent)
		if err != nil {
			t.Fatalf("query inserted read: %v", err)
		}
		if !userAgent.Valid || userAgent.String != "Mozilla/5.0" {
			t.Errorf("user_agent = %+v, want Mozilla/5.0", userAgent)
		}
		if !referrer.Valid || referrer.String != "example.com" {
			t.Errorf("referrer = %+v, want example.com", referrer)
		}
		if country.Valid {
			t.Errorf("expected NULL country, got %+v", country)
		}
		if readTime != 5000 || scrollPercent != 100 {
			t.Errorf("metrics = (%d, %d), want (5000, 100)", readTime, scrollPercent)
		}
	})

	t.Run("rejects duplicate request_id", func(t *testing.T) {
		_, err := rw.InsertRead(ctx, ReadInit{
			ViewInit: ViewInit{
				RequestID: "req-1",
				Path:      "/blog/hello/",
			},
			ReadTime:      6000,
			ScrollPercent: 25,
		})
		if err == nil {
			t.Fatal("expected error for duplicate request_id")
		}
	})

	t.Run("read-only store rejects InsertRead", func(t *testing.T) {
		ro, err := Open(ctx, dbPath, 1, true)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ro.Close() })

		if _, err := ro.InsertRead(ctx, ReadInit{
			ViewInit:      ViewInit{RequestID: "req-ro", Path: "/blog/hello/"},
			ReadTime:      5000,
			ScrollPercent: 50,
		}); err == nil {
			t.Fatal("expected read-only store to reject InsertRead")
		}
	})
}

func TestGetReadStats(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "read-stats.sqlite3")

	rw, err := Open(ctx, dbPath, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rw.Close() })
	if err := rw.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	ro, err := Open(ctx, dbPath, 2, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ro.Close() })

	base := time.Date(2026, time.December, 20, 10, 0, 0, 0, time.UTC)
	since := base
	until := base.Add(7 * 24 * time.Hour)

	t.Run("empty window returns zero stats", func(t *testing.T) {
		stats, err := ro.GetReadStats(ctx, since, until)
		if err != nil {
			t.Fatal(err)
		}
		if stats.TotalReads != 0 || stats.MedianReadTimeMS != 0 || stats.CompletionRate != 0 || len(stats.Pages) != 0 {
			t.Errorf("empty stats = %+v, want zeros", stats)
		}
	})

	type seedRead struct {
		reqID         string
		path          string
		readTimeMS    int
		scrollPercent int
		createdAt     time.Time
	}

	seeds := []seedRead{
		// /blog/a/: 3 reads (times: 10s, 30s, 90s -> median 30s; scroll: 50, 75, 100 -> 2/3 completed)
		{"r1", "/blog/a/", 10000, 50, base.Add(1 * time.Hour)},
		{"r2", "/blog/a/", 90000, 100, base.Add(2 * time.Hour)},
		{"r3", "/blog/a/", 30000, 75, base.Add(3 * time.Hour)},
		// /blog/b/: 2 reads (times: 20s, 40s -> median 30s; scroll: 25, 100 -> 1/2 completed)
		{"r4", "/blog/b/", 20000, 25, base.Add(4 * time.Hour)},
		{"r5", "/blog/b/", 40000, 100, base.Add(5 * time.Hour)},
		// 4 more distinct pages with 1 read each to verify top-5 limit and tie-breaking
		{"r6", "/blog/f/", 60000, 100, base.Add(6 * time.Hour)},
		{"r7", "/blog/c/", 50000, 0, base.Add(7 * time.Hour)},
		{"r8", "/blog/d/", 70000, 75, base.Add(8 * time.Hour)},
		{"r9", "/blog/e/", 80000, 25, base.Add(9 * time.Hour)},
		// Outside window: before since and at exact until (exclusive)
		{"r-old", "/blog/a/", 5000, 0, base.Add(-1 * time.Second)},
		{"r-end", "/blog/a/", 5000, 0, until},
	}

	for _, r := range seeds {
		_, err := rw.db.ExecContext(ctx,
			`INSERT INTO reads(request_id, path, read_time_ms, scroll_percent, created_at) VALUES(?, ?, ?, ?, ?)`,
			r.reqID, r.path, r.readTimeMS, r.scrollPercent, r.createdAt.UTC().Format(time.RFC3339),
		)
		if err != nil {
			t.Fatalf("seed read %q: %v", r.reqID, err)
		}
	}

	t.Run("aggregates count, median time, completion rate, and top 5 pages", func(t *testing.T) {
		stats, err := ro.GetReadStats(ctx, since, until)
		if err != nil {
			t.Fatal(err)
		}

		// 9 reads inside window; sorted times: 10k, 20k, 30k, 40k, 50k, 60k, 70k, 80k, 90k -> median 50k.
		// Completed (>=75): r2(100), r3(75), r5(100), r6(100), r8(75) -> 5/9.
		if stats.TotalReads != 9 {
			t.Errorf("TotalReads = %d, want 9", stats.TotalReads)
		}
		if stats.MedianReadTimeMS != 50000 {
			t.Errorf("MedianReadTimeMS = %d, want 50000", stats.MedianReadTimeMS)
		}
		wantCompletion := 5.0 / 9.0
		if math.Abs(stats.CompletionRate-wantCompletion) > 1e-9 {
			t.Errorf("CompletionRate = %v, want %v", stats.CompletionRate, wantCompletion)
		}

		if len(stats.Pages) != 5 {
			t.Fatalf("len(Pages) = %d, want 5: %+v", len(stats.Pages), stats.Pages)
		}

		// Order: /blog/a/ (3), /blog/b/ (2), then alphabetical among 1-read pages: c, d, e (f excluded).
		wantPaths := []string{"/blog/a/", "/blog/b/", "/blog/c/", "/blog/d/", "/blog/e/"}
		for i, wantPath := range wantPaths {
			if stats.Pages[i].Path != wantPath {
				t.Errorf("Pages[%d].Path = %q, want %q", i, stats.Pages[i].Path, wantPath)
			}
		}

		if stats.Pages[0].Count != 3 || stats.Pages[0].MedianReadTimeMS != 30000 || math.Abs(stats.Pages[0].CompletionRate-2.0/3.0) > 1e-9 {
			t.Errorf("Pages[0] = %+v, want count=3 median=30000 completion=2/3", stats.Pages[0])
		}
		if stats.Pages[1].Count != 2 || stats.Pages[1].MedianReadTimeMS != 30000 || math.Abs(stats.Pages[1].CompletionRate-0.5) > 1e-9 {
			t.Errorf("Pages[1] = %+v, want count=2 median=30000 completion=0.5", stats.Pages[1])
		}
	})

	t.Run("even read count averages the two middle values", func(t *testing.T) {
		// Window containing only r1 (10s) and r2 (90s) -> median 50s, completion 0.5
		stats, err := ro.GetReadStats(ctx, base.Add(30*time.Minute), base.Add(2*time.Hour+30*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if stats.TotalReads != 2 {
			t.Fatalf("TotalReads = %d, want 2", stats.TotalReads)
		}
		if stats.MedianReadTimeMS != 50000 {
			t.Errorf("MedianReadTimeMS = %d, want 50000", stats.MedianReadTimeMS)
		}
		if math.Abs(stats.CompletionRate-0.5) > 1e-9 {
			t.Errorf("CompletionRate = %v, want 0.5", stats.CompletionRate)
		}
	})
}
