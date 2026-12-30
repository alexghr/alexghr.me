package state

import (
	"context"
	"database/sql"
	"math"
	"slices"
	"testing"
	"time"
)

type seedRead struct {
	requestID     string
	path          string
	userAgent     *string
	referrer      *string
	country       *string
	utmSource     *string
	readTimeMS    int
	scrollPercent int
	createdAt     time.Time
}

func seedReads(t *testing.T, rw *Store, reads []seedRead) {
	t.Helper()
	ctx := context.Background()
	for _, r := range reads {
		_, err := rw.db.ExecContext(ctx,
			`INSERT INTO reads(request_id, path, user_agent, referrer, country, utm_source, read_time_ms, scroll_percent, created_at)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.requestID, r.path, r.userAgent, r.referrer, r.country, r.utmSource, r.readTimeMS, r.scrollPercent, r.createdAt.UTC().Format(time.RFC3339),
		)
		if err != nil {
			t.Fatalf("seed read %q: %v", r.requestID, err)
		}
	}
}

func seedReadsTestDB(t *testing.T, reads []seedRead) (*Store, *Store) {
	t.Helper()
	rw, ro := openTestStores(t)
	seedReads(t, rw, reads)
	return rw, ro
}

func TestInsertRead(t *testing.T) {
	ctx := context.Background()
	rw, ro := openTestStores(t)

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
				UserAgent: ptr("Mozilla/5.0"),
				Referrer:  ptr("news.ycombinator.com"),
				Country:   ptr("GB"),
				UTMSource: ptr("hn"),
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
			requestID, path, createdAt              string
			userAgent, referrer, country, utmSource sql.NullString
			readTime, scrollPercent                 int
		)
		err = rw.db.QueryRowContext(ctx,
			`SELECT request_id, path, user_agent, referrer, country, utm_source, read_time_ms, scroll_percent, created_at
			FROM reads WHERE id = ?`, got.ID,
		).Scan(&requestID, &path, &userAgent, &referrer, &country, &utmSource, &readTime, &scrollPercent, &createdAt)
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
		if !utmSource.Valid || utmSource.String != *input.UTMSource {
			t.Errorf("utm_source = %+v, want %q", utmSource, *input.UTMSource)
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
				UserAgent: ptr("Mozilla/5.0"),
				Referrer:  ptr("example.com"),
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
	rw, ro := openTestStores(t)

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

	seedReads(t, rw, []seedRead{
		// /blog/a/: 3 reads (times: 10s, 30s, 90s -> median 30s; scroll: 50, 75, 100 -> 2/3 completed)
		{requestID: "r1", path: "/blog/a/", readTimeMS: 10000, scrollPercent: 50, createdAt: base.Add(1 * time.Hour)},
		{requestID: "r2", path: "/blog/a/", readTimeMS: 90000, scrollPercent: 100, createdAt: base.Add(2 * time.Hour)},
		{requestID: "r3", path: "/blog/a/", readTimeMS: 30000, scrollPercent: 75, createdAt: base.Add(3 * time.Hour)},
		// /blog/b/: 2 reads (times: 20s, 40s -> median 30s; scroll: 25, 100 -> 1/2 completed)
		{requestID: "r4", path: "/blog/b/", readTimeMS: 20000, scrollPercent: 25, createdAt: base.Add(4 * time.Hour)},
		{requestID: "r5", path: "/blog/b/", readTimeMS: 40000, scrollPercent: 100, createdAt: base.Add(5 * time.Hour)},
		// 4 more distinct pages with 1 read each to verify top-5 limit and tie-breaking
		{requestID: "r6", path: "/blog/f/", readTimeMS: 60000, scrollPercent: 100, createdAt: base.Add(6 * time.Hour)},
		{requestID: "r7", path: "/blog/c/", readTimeMS: 50000, scrollPercent: 0, createdAt: base.Add(7 * time.Hour)},
		{requestID: "r8", path: "/blog/d/", readTimeMS: 70000, scrollPercent: 75, createdAt: base.Add(8 * time.Hour)},
		{requestID: "r9", path: "/blog/e/", readTimeMS: 80000, scrollPercent: 25, createdAt: base.Add(9 * time.Hour)},
		// Outside window: before since and at exact until (exclusive)
		{requestID: "r-old", path: "/blog/a/", readTimeMS: 5000, scrollPercent: 0, createdAt: base.Add(-1 * time.Second)},
		{requestID: "r-end", path: "/blog/a/", readTimeMS: 5000, scrollPercent: 0, createdAt: until},
	})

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

	t.Run("aggregates non-post page paths alongside posts", func(t *testing.T) {
		nonPostBase := base.Add(48 * time.Hour)
		seedReads(t, rw, []seedRead{
			{requestID: "np1", path: "/", readTimeMS: 3000, scrollPercent: 100, createdAt: nonPostBase.Add(1 * time.Minute)},
			{requestID: "np2", path: "/", readTimeMS: 5000, scrollPercent: 100, createdAt: nonPostBase.Add(2 * time.Minute)},
			{requestID: "np3", path: "/blog/", readTimeMS: 4000, scrollPercent: 50, createdAt: nonPostBase.Add(3 * time.Minute)},
			{requestID: "np4", path: "/blog/a/", readTimeMS: 30000, scrollPercent: 75, createdAt: nonPostBase.Add(4 * time.Minute)},
		})

		stats, err := ro.GetReadStats(ctx, nonPostBase, nonPostBase.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if stats.TotalReads != 4 {
			t.Fatalf("TotalReads = %d, want 4", stats.TotalReads)
		}
		// Sorted times: 3000, 4000, 5000, 30000 -> median 4500; completed (>=75): 3/4.
		if stats.MedianReadTimeMS != 4500 {
			t.Errorf("MedianReadTimeMS = %d, want 4500", stats.MedianReadTimeMS)
		}
		if math.Abs(stats.CompletionRate-0.75) > 1e-9 {
			t.Errorf("CompletionRate = %v, want 0.75", stats.CompletionRate)
		}
		if len(stats.Pages) != 3 {
			t.Fatalf("len(Pages) = %d, want 3: %+v", len(stats.Pages), stats.Pages)
		}
		wantPaths := []string{"/", "/blog/", "/blog/a/"}
		for i, wantPath := range wantPaths {
			if stats.Pages[i].Path != wantPath {
				t.Errorf("Pages[%d].Path = %q, want %q", i, stats.Pages[i].Path, wantPath)
			}
		}
		if stats.Pages[0].Count != 2 || stats.Pages[0].MedianReadTimeMS != 4000 || math.Abs(stats.Pages[0].CompletionRate-1.0) > 1e-9 {
			t.Errorf("Pages[0] = %+v, want path=/ count=2 median=4000 completion=1", stats.Pages[0])
		}
	})
}

func TestReadAnalyticsQueries(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, time.December, 20, 10, 0, 0, 0, time.UTC)

	_, ro := seedReadsTestDB(t, []seedRead{
		{
			requestID:     "rd1",
			path:          "/blog/go-post/",
			userAgent:     ptr("Mozilla/5.0"),
			referrer:      ptr("news.ycombinator.com"),
			country:       ptr("US"),
			utmSource:     ptr("hn"),
			readTimeMS:    10000,
			scrollPercent: 50,
			createdAt:     base.Add(10 * time.Second),
		},
		{
			requestID:     "rd2",
			path:          "/blog/go-post/",
			userAgent:     ptr("Mozilla/5.0"),
			referrer:      ptr("news.ycombinator.com"),
			country:       ptr("GB"),
			utmSource:     ptr("hn"),
			readTimeMS:    30000,
			scrollPercent: 100,
			createdAt:     base.Add(40 * time.Second),
		},
		{
			requestID:     "rd3",
			path:          "/blog/go-post/",
			userAgent:     ptr("Safari/605"),
			referrer:      nil,
			country:       nil,
			utmSource:     nil,
			readTimeMS:    20000,
			scrollPercent: 75,
			createdAt:     base.Add(2*time.Minute + 5*time.Second),
		},
		{
			requestID:     "rd4",
			path:          "/blog/other/",
			userAgent:     ptr("Firefox/130"),
			referrer:      ptr("lobste.rs"),
			country:       ptr("US"),
			utmSource:     ptr("lobsters"),
			readTimeMS:    60000,
			scrollPercent: 95,
			createdAt:     base.Add(1*time.Hour + 15*time.Minute),
		},
		{
			requestID:     "rd5",
			path:          "/",
			userAgent:     nil,
			referrer:      nil,
			country:       ptr("DE"),
			utmSource:     nil,
			readTimeMS:    5000,
			scrollPercent: 20,
			createdAt:     base.Add(27 * time.Hour),
		},
		{
			// Outside window (before since)
			requestID:     "rd-old",
			path:          "/blog/go-post/",
			referrer:      ptr("old.example"),
			country:       ptr("US"),
			utmSource:     ptr("old"),
			readTimeMS:    99999,
			scrollPercent: 100,
			createdAt:     base.Add(-1 * time.Second),
		},
		{
			// Outside window (at exact until bound, which is exclusive)
			requestID:     "rd-end",
			path:          "/blog/go-post/",
			referrer:      ptr("end.example"),
			country:       ptr("US"),
			utmSource:     ptr("end"),
			readTimeMS:    99999,
			scrollPercent: 100,
			createdAt:     base.Add(48 * time.Hour),
		},
	})

	since := base
	until := base.Add(48 * time.Hour)

	t.Run("GetReadStatsFiltered unfiltered", func(t *testing.T) {
		stats, err := ro.GetReadStatsFiltered(ctx, ReadStatsFilter{
			Since: since,
			Until: until,
			Limit: 10,
		})
		if err != nil {
			t.Fatal(err)
		}

		if stats.TotalReads != 5 || stats.AvgReadTimeMS != 25000 || stats.MinReadTimeMS != 5000 || stats.MaxReadTimeMS != 60000 || stats.AvgScrollPercent != 68 {
			t.Errorf("unexpected summary: %+v", stats)
		}

		wantPages := []ReadGroupStats{
			{Value: "/blog/go-post/", Count: 3, AvgReadTimeMS: 20000, AvgScrollPercent: 75},
			{Value: "/", Count: 1, AvgReadTimeMS: 5000, AvgScrollPercent: 20},
			{Value: "/blog/other/", Count: 1, AvgReadTimeMS: 60000, AvgScrollPercent: 95},
		}
		if !slices.Equal(stats.Pages, wantPages) {
			t.Errorf("Pages = %+v, want %+v", stats.Pages, wantPages)
		}

		// Tie between "" (2) and "news.ycombinator.com" (2) breaks alphabetically.
		wantReferrers := []ReadGroupStats{
			{Value: "", Count: 2, AvgReadTimeMS: 12500, AvgScrollPercent: 47.5},
			{Value: "news.ycombinator.com", Count: 2, AvgReadTimeMS: 20000, AvgScrollPercent: 75},
			{Value: "lobste.rs", Count: 1, AvgReadTimeMS: 60000, AvgScrollPercent: 95},
		}
		if !slices.Equal(stats.Referrers, wantReferrers) {
			t.Errorf("Referrers = %+v, want %+v", stats.Referrers, wantReferrers)
		}

		wantCountries := []ReadGroupStats{
			{Value: "US", Count: 2, AvgReadTimeMS: 35000, AvgScrollPercent: 72.5},
			{Value: "", Count: 1, AvgReadTimeMS: 20000, AvgScrollPercent: 75},
			{Value: "DE", Count: 1, AvgReadTimeMS: 5000, AvgScrollPercent: 20},
			{Value: "GB", Count: 1, AvgReadTimeMS: 30000, AvgScrollPercent: 100},
		}
		if !slices.Equal(stats.Countries, wantCountries) {
			t.Errorf("Countries = %+v, want %+v", stats.Countries, wantCountries)
		}

		// Tie between "" (2) and "hn" (2) breaks alphabetically.
		wantUTMSources := []ReadGroupStats{
			{Value: "", Count: 2, AvgReadTimeMS: 12500, AvgScrollPercent: 47.5},
			{Value: "hn", Count: 2, AvgReadTimeMS: 20000, AvgScrollPercent: 75},
			{Value: "lobsters", Count: 1, AvgReadTimeMS: 60000, AvgScrollPercent: 95},
		}
		if !slices.Equal(stats.UTMSources, wantUTMSources) {
			t.Errorf("UTMSources = %+v, want %+v", stats.UTMSources, wantUTMSources)
		}
	})

	t.Run("GetReadStatsFiltered filtered by path and limit", func(t *testing.T) {
		stats, err := ro.GetReadStatsFiltered(ctx, ReadStatsFilter{
			Since: since,
			Until: until,
			Path:  ptr("/blog/go-post/"),
			Limit: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		if stats.TotalReads != 3 || stats.AvgReadTimeMS != 20000 || stats.MinReadTimeMS != 10000 || stats.MaxReadTimeMS != 30000 || stats.AvgScrollPercent != 75 {
			t.Errorf("unexpected filtered summary: %+v", stats)
		}
		if len(stats.Pages) != 1 || stats.Pages[0].Value != "/blog/go-post/" {
			t.Errorf("Pages = %+v, want single /blog/go-post/", stats.Pages)
		}
		if len(stats.Referrers) != 1 || stats.Referrers[0].Value != "news.ycombinator.com" {
			t.Errorf("Referrers = %+v, want top referrer news.ycombinator.com", stats.Referrers)
		}
		if len(stats.UTMSources) != 1 || stats.UTMSources[0].Value != "hn" || stats.UTMSources[0].Count != 2 {
			t.Errorf("UTMSources = %+v, want top utm_source hn (count 2)", stats.UTMSources)
		}
	})

	t.Run("GetReadStatsFiltered empty range", func(t *testing.T) {
		stats, err := ro.GetReadStatsFiltered(ctx, ReadStatsFilter{
			Since: base.Add(72 * time.Hour),
			Until: base.Add(96 * time.Hour),
			Limit: 10,
		})
		if err != nil {
			t.Fatal(err)
		}
		if stats.TotalReads != 0 || stats.AvgReadTimeMS != 0 || stats.MinReadTimeMS != 0 || stats.MaxReadTimeMS != 0 || stats.AvgScrollPercent != 0 {
			t.Errorf("expected zero summary for empty range, got %+v", stats)
		}
		if stats.Pages == nil || len(stats.Pages) != 0 || stats.Referrers == nil || len(stats.Referrers) != 0 || stats.Countries == nil || len(stats.Countries) != 0 || stats.UTMSources == nil || len(stats.UTMSources) != 0 {
			t.Errorf("expected non-nil empty slices, got %+v", stats)
		}
	})

	t.Run("GetReadTimeseries minute hour day", func(t *testing.T) {
		minuteBuckets, err := ro.GetReadTimeseries(ctx, ReadTimeseriesFilter{
			Since:       since,
			Until:       base.Add(10 * time.Minute),
			Granularity: GranularityMinute,
		})
		if err != nil {
			t.Fatal(err)
		}
		wantMinute := []ReadBucket{
			{Bucket: base, Count: 2, AvgReadTimeMS: 20000, AvgScrollPercent: 75},
			{Bucket: base.Add(2 * time.Minute), Count: 1, AvgReadTimeMS: 20000, AvgScrollPercent: 75},
		}
		if !slices.Equal(minuteBuckets, wantMinute) {
			t.Errorf("minute buckets = %+v, want %+v", minuteBuckets, wantMinute)
		}

		hourBuckets, err := ro.GetReadTimeseries(ctx, ReadTimeseriesFilter{
			Since:       since,
			Until:       until,
			Granularity: GranularityHour,
		})
		if err != nil {
			t.Fatal(err)
		}
		wantHour := []ReadBucket{
			{Bucket: base, Count: 3, AvgReadTimeMS: 20000, AvgScrollPercent: 75},
			{Bucket: base.Add(1 * time.Hour), Count: 1, AvgReadTimeMS: 60000, AvgScrollPercent: 95},
			{Bucket: base.Add(27 * time.Hour), Count: 1, AvgReadTimeMS: 5000, AvgScrollPercent: 20},
		}
		if !slices.Equal(hourBuckets, wantHour) {
			t.Errorf("hour buckets = %+v, want %+v", hourBuckets, wantHour)
		}

		dayBuckets, err := ro.GetReadTimeseries(ctx, ReadTimeseriesFilter{
			Since:       since,
			Until:       until,
			Granularity: GranularityDay,
			Path:        ptr("/blog/go-post/"),
		})
		if err != nil {
			t.Fatal(err)
		}
		wantDay := []ReadBucket{
			{Bucket: time.Date(2026, time.December, 20, 0, 0, 0, 0, time.UTC), Count: 3, AvgReadTimeMS: 20000, AvgScrollPercent: 75},
		}
		if !slices.Equal(dayBuckets, wantDay) {
			t.Errorf("day buckets = %+v, want %+v", dayBuckets, wantDay)
		}

		if _, err := ro.GetReadTimeseries(ctx, ReadTimeseriesFilter{
			Since:       since,
			Until:       until,
			Granularity: "week",
		}); err == nil {
			t.Error("expected invalid granularity error")
		}
	})

	t.Run("ListReads", func(t *testing.T) {
		all, err := ro.ListReads(ctx, ListReadsFilter{
			Since: since,
			Until: until,
			Limit: 3,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(all) != 3 {
			t.Fatalf("len(reads) = %d, want 3", len(all))
		}
		if all[0].RequestID != "rd5" || all[0].UTMSource != "" || all[1].RequestID != "rd4" || all[1].UTMSource != "lobsters" || all[2].RequestID != "rd3" || all[2].UTMSource != "" {
			t.Errorf("unexpected newest-first order or utm_source: %+v", all)
		}

		directNoCountry, err := ro.ListReads(ctx, ListReadsFilter{
			Since:     since,
			Until:     until,
			Referrer:  ptr(""),
			Country:   ptr(""),
			UTMSource: ptr(""),
			Limit:     10,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(directNoCountry) != 1 || directNoCountry[0].RequestID != "rd3" {
			t.Errorf("direct/no-country/no-utm reads = %+v, want [rd3]", directNoCountry)
		}

		filtered, err := ro.ListReads(ctx, ListReadsFilter{
			Since:            since,
			Until:            until,
			Path:             ptr("/blog/go-post/"),
			Referrer:         ptr("news.ycombinator.com"),
			Country:          ptr("US"),
			UTMSource:        ptr("hn"),
			MinReadTimeMS:    ptr(10000),
			MinScrollPercent: ptr(50),
			Limit:            10,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(filtered) != 1 || filtered[0].RequestID != "rd1" || filtered[0].UTMSource != "hn" || filtered[0].ReadTimeMS != 10000 || filtered[0].ScrollPercent != 50 {
			t.Errorf("filtered reads = %+v, want single rd1 with metrics and utm_source", filtered)
		}

		byUTMSource, err := ro.ListReads(ctx, ListReadsFilter{
			Since:     since,
			Until:     until,
			UTMSource: ptr("lobsters"),
			Limit:     10,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(byUTMSource) != 1 || byUTMSource[0].RequestID != "rd4" {
			t.Errorf("utm_source reads = %+v, want [rd4]", byUTMSource)
		}

		deepReads, err := ro.ListReads(ctx, ListReadsFilter{
			Since:            since,
			Until:            until,
			MinReadTimeMS:    ptr(25000),
			MinScrollPercent: ptr(90),
			Limit:            10,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(deepReads) != 2 || deepReads[0].RequestID != "rd4" || deepReads[1].RequestID != "rd2" {
			t.Errorf("deep reads = %+v, want [rd4 rd2]", deepReads)
		}
	})
}

func TestReadFractionalTimeBounds(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, time.December, 20, 12, 0, 0, 0, time.UTC)

	_, ro := seedReadsTestDB(t, []seedRead{
		{
			requestID:     "at-10",
			path:          "/first",
			readTimeMS:    10000,
			scrollPercent: 40,
			createdAt:     base.Add(10 * time.Second),
		},
		{
			requestID:     "at-11",
			path:          "/second",
			readTimeMS:    20000,
			scrollPercent: 80,
			createdAt:     base.Add(11 * time.Second),
		},
	})

	since := base.Add(10*time.Second + 500*time.Millisecond)
	until := base.Add(11*time.Second + 500*time.Millisecond)

	stats, err := ro.GetReadStatsFiltered(ctx, ReadStatsFilter{Since: since, Until: until, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	wantPages := []ReadGroupStats{{Value: "/second", Count: 1, AvgReadTimeMS: 20000, AvgScrollPercent: 80}}
	if stats.TotalReads != 1 || !slices.Equal(stats.Pages, wantPages) {
		t.Errorf("stats = %+v, want total=1 pages=%+v", stats, wantPages)
	}

	reads, err := ro.ListReads(ctx, ListReadsFilter{Since: since, Until: until, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(reads) != 1 || reads[0].RequestID != "at-11" {
		t.Errorf("ListReads = %+v, want [at-11]", reads)
	}

	buckets, err := ro.GetReadTimeseries(ctx, ReadTimeseriesFilter{
		Since:       since,
		Until:       until,
		Granularity: GranularityMinute,
	})
	if err != nil {
		t.Fatal(err)
	}
	wantBuckets := []ReadBucket{{Bucket: base, Count: 1, AvgReadTimeMS: 20000, AvgScrollPercent: 80}}
	if !slices.Equal(buckets, wantBuckets) {
		t.Errorf("GetReadTimeseries = %+v, want %+v", buckets, wantBuckets)
	}
}
