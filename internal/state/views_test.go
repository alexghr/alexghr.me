package state

import (
	"context"
	"slices"
	"testing"
	"time"
)

type seedView struct {
	requestID string
	path      string
	userAgent *string
	referrer  *string
	country   *string
	utmSource *string
	status    *int
	createdAt time.Time
}

func seedViewsTestDB(t *testing.T, views []seedView) (*Store, *Store) {
	t.Helper()
	ctx := context.Background()
	rw, ro := openTestStores(t)

	for _, v := range views {
		_, err := rw.db.ExecContext(ctx,
			`INSERT INTO views(request_id, path, user_agent, referrer, country, utm_source, status, created_at)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?)`,
			v.requestID, v.path, v.userAgent, v.referrer, v.country, v.utmSource, v.status, v.createdAt.UTC().Format(time.RFC3339),
		)
		if err != nil {
			t.Fatalf("seed view %q: %v", v.requestID, err)
		}
	}

	return rw, ro
}

func TestOpenReadOnlyRejectsWrites(t *testing.T) {
	ctx := context.Background()
	_, ro := seedViewsTestDB(t, nil)

	if _, err := ro.InsertView(ctx, ViewInit{RequestID: "req-ro", Path: "/"}); err == nil {
		t.Fatal("expected read-only store to reject InsertView")
	}

	if _, err := ro.AddPost(ctx, PostInit{
		PostMetadataInit: PostMetadataInit{Slug: "ro-post", Title: "RO"},
		Body:             "<p>no</p>",
		BodyType:         PostBodyHtml,
	}); err == nil {
		t.Fatal("expected read-only store to reject AddPost")
	}

	if _, err := Open(ctx, ":memory:", 1, true); err == nil {
		t.Fatal("expected read-only :memory: open to fail")
	}
}

func TestViewAnalyticsQueries(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, time.December, 20, 10, 0, 0, 0, time.UTC)

	_, ro := seedViewsTestDB(t, []seedView{
		{
			requestID: "r1",
			path:      "/blog/go-post/",
			userAgent: ptr("Mozilla/5.0"),
			referrer:  ptr("news.ycombinator.com"),
			country:   ptr("US"),
			utmSource: ptr("hn"),
			status:    ptr(200),
			createdAt: base.Add(10 * time.Second),
		},
		{
			requestID: "r2",
			path:      "/blog/go-post/",
			userAgent: ptr("Mozilla/5.0"),
			referrer:  ptr("news.ycombinator.com"),
			country:   ptr("GB"),
			utmSource: ptr("hn"),
			status:    ptr(200),
			createdAt: base.Add(40 * time.Second),
		},
		{
			requestID: "r3",
			path:      "/blog/go-post/",
			userAgent: ptr("GPTBot/1.0"),
			referrer:  nil,
			country:   nil,
			utmSource: nil,
			status:    ptr(200),
			createdAt: base.Add(2*time.Minute + 5*time.Second),
		},
		{
			requestID: "r4",
			path:      "/missing",
			userAgent: ptr("GPTBot/1.0"),
			referrer:  ptr("example.com"),
			country:   ptr("US"),
			utmSource: ptr("newsletter"),
			status:    ptr(404),
			createdAt: base.Add(1*time.Hour + 15*time.Minute),
		},
		{
			requestID: "r5",
			path:      "/",
			userAgent: nil,
			referrer:  nil,
			country:   ptr("DE"),
			utmSource: ptr("rss"),
			status:    ptr(200),
			createdAt: base.Add(24*time.Hour + 3*time.Hour),
		},
		{
			// Outside window (before since)
			requestID: "r-old",
			path:      "/blog/go-post/",
			userAgent: ptr("OldBot"),
			referrer:  ptr("old.example"),
			country:   ptr("US"),
			utmSource: ptr("old"),
			status:    ptr(200),
			createdAt: base.Add(-1 * time.Second),
		},
		{
			// Outside window (at exact until bound, which is exclusive)
			requestID: "r-end",
			path:      "/blog/go-post/",
			userAgent: ptr("EndBot"),
			referrer:  ptr("end.example"),
			country:   ptr("US"),
			utmSource: ptr("end"),
			status:    ptr(200),
			createdAt: base.Add(48 * time.Hour),
		},
	})

	since := base
	until := base.Add(48 * time.Hour)

	t.Run("GetViewStatsFiltered", func(t *testing.T) {
		stats, err := ro.GetViewStatsFiltered(ctx, ViewStatsFilter{
			Since: since,
			Until: until,
			Limit: 10,
		})
		if err != nil {
			t.Fatal(err)
		}

		wantPages := []ViewCount{
			{Value: "/blog/go-post/", Count: 3},
			{Value: "/", Count: 1},
		}
		if !slices.Equal(stats.Pages, wantPages) {
			t.Errorf("Pages = %+v, want %+v", stats.Pages, wantPages)
		}

		wantUTMSources := []ViewCount{
			{Value: "hn", Count: 2},
			{Value: "", Count: 1},
			{Value: "rss", Count: 1},
		}
		if !slices.Equal(stats.UTMSources, wantUTMSources) {
			t.Errorf("UTMSources = %+v, want %+v", stats.UTMSources, wantUTMSources)
		}

		wantErrors := []ViewCount{
			{Value: "/missing", Count: 1},
		}
		if !slices.Equal(stats.Errors, wantErrors) {
			t.Errorf("Errors = %+v, want %+v", stats.Errors, wantErrors)
		}

		wantStatuses := []StatusCount{
			{Status: 200, Count: 4},
			{Status: 404, Count: 1},
		}
		if !slices.Equal(stats.Statuses, wantStatuses) {
			t.Errorf("Statuses = %+v, want %+v", stats.Statuses, wantStatuses)
		}

		emptyStats, err := ro.GetViewStatsFiltered(ctx, ViewStatsFilter{
			Since: base.Add(72 * time.Hour),
			Until: base.Add(96 * time.Hour),
			Limit: 10,
		})
		if err != nil {
			t.Fatal(err)
		}
		if emptyStats.UTMSources == nil || len(emptyStats.UTMSources) != 0 {
			t.Errorf("expected non-nil empty UTMSources, got %+v", emptyStats.UTMSources)
		}
	})

	t.Run("GetViewTimeseries minute hour day", func(t *testing.T) {
		minuteBuckets, err := ro.GetViewTimeseries(ctx, ViewTimeseriesFilter{
			Since:       since,
			Until:       base.Add(10 * time.Minute),
			Granularity: GranularityMinute,
		})
		if err != nil {
			t.Fatal(err)
		}
		wantMinute := []ViewBucket{
			{Bucket: base, Count: 2},
			{Bucket: base.Add(2 * time.Minute), Count: 1},
		}
		if !slices.Equal(minuteBuckets, wantMinute) {
			t.Errorf("minute buckets = %+v, want %+v", minuteBuckets, wantMinute)
		}

		hourBuckets, err := ro.GetViewTimeseries(ctx, ViewTimeseriesFilter{
			Since:       since,
			Until:       until,
			Granularity: GranularityHour,
		})
		if err != nil {
			t.Fatal(err)
		}
		wantHour := []ViewBucket{
			{Bucket: base, Count: 3},
			{Bucket: base.Add(1 * time.Hour), Count: 1},
			{Bucket: base.Add(27 * time.Hour), Count: 1},
		}
		if !slices.Equal(hourBuckets, wantHour) {
			t.Errorf("hour buckets = %+v, want %+v", hourBuckets, wantHour)
		}

		dayBuckets, err := ro.GetViewTimeseries(ctx, ViewTimeseriesFilter{
			Since:       since,
			Until:       until,
			Granularity: GranularityDay,
			Status:      ptr(200),
		})
		if err != nil {
			t.Fatal(err)
		}
		wantDay := []ViewBucket{
			{Bucket: time.Date(2026, time.December, 20, 0, 0, 0, 0, time.UTC), Count: 3},
			{Bucket: time.Date(2026, time.December, 21, 0, 0, 0, 0, time.UTC), Count: 1},
		}
		if !slices.Equal(dayBuckets, wantDay) {
			t.Errorf("day buckets = %+v, want %+v", dayBuckets, wantDay)
		}

		if _, err := ro.GetViewTimeseries(ctx, ViewTimeseriesFilter{
			Since:       since,
			Until:       until,
			Granularity: "week",
		}); err == nil {
			t.Error("expected invalid granularity error")
		}
	})

	t.Run("GetUserAgents", func(t *testing.T) {
		agents, err := ro.GetUserAgents(ctx, ViewStatsFilter{
			Since: since,
			Until: until,
			Limit: 10,
		})
		if err != nil {
			t.Fatal(err)
		}
		// Tie between GPTBot/1.0 (2) and Mozilla/5.0 (2) breaks alphabetically.
		want := []ViewCount{
			{Value: "GPTBot/1.0", Count: 2},
			{Value: "Mozilla/5.0", Count: 2},
			{Value: "", Count: 1},
		}
		if !slices.Equal(agents, want) {
			t.Errorf("UserAgents = %+v, want %+v", agents, want)
		}

		filtered, err := ro.GetUserAgents(ctx, ViewStatsFilter{
			Since:  since,
			Until:  until,
			Path:   ptr("/blog/go-post/"),
			Status: ptr(200),
			Limit:  1,
		})
		if err != nil {
			t.Fatal(err)
		}
		wantFiltered := []ViewCount{
			{Value: "Mozilla/5.0", Count: 2},
		}
		if !slices.Equal(filtered, wantFiltered) {
			t.Errorf("filtered UserAgents = %+v, want %+v", filtered, wantFiltered)
		}
	})

	t.Run("ListViews", func(t *testing.T) {
		all, err := ro.ListViews(ctx, ListViewsFilter{
			Since: since,
			Until: until,
			Limit: 3,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(all) != 3 {
			t.Fatalf("len(views) = %d, want 3", len(all))
		}
		if all[0].RequestID != "r5" || all[0].UTMSource != "rss" || all[1].RequestID != "r4" || all[1].UTMSource != "newsletter" || all[2].RequestID != "r3" || all[2].UTMSource != "" {
			t.Errorf("unexpected newest-first order or utm_source: %+v", all)
		}

		directNoCountry, err := ro.ListViews(ctx, ListViewsFilter{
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
		if len(directNoCountry) != 1 || directNoCountry[0].RequestID != "r3" {
			t.Errorf("direct/no-country/no-utm views = %+v, want [r3]", directNoCountry)
		}

		byRefAndCountry, err := ro.ListViews(ctx, ListViewsFilter{
			Since:     since,
			Until:     until,
			Path:      ptr("/blog/go-post/"),
			Referrer:  ptr("news.ycombinator.com"),
			Country:   ptr("US"),
			UTMSource: ptr("hn"),
			Status:    ptr(200),
			Limit:     10,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(byRefAndCountry) != 1 || byRefAndCountry[0].RequestID != "r1" || byRefAndCountry[0].UTMSource != "hn" {
			t.Errorf("filtered views = %+v, want [r1]", byRefAndCountry)
		}

		byUTMSource, err := ro.ListViews(ctx, ListViewsFilter{
			Since:     since,
			Until:     until,
			UTMSource: ptr("rss"),
			Limit:     10,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(byUTMSource) != 1 || byUTMSource[0].RequestID != "r5" {
			t.Errorf("utm_source views = %+v, want [r5]", byUTMSource)
		}
	})
}

func TestViewFractionalTimeBounds(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, time.December, 20, 12, 0, 0, 0, time.UTC)

	_, ro := seedViewsTestDB(t, []seedView{
		{
			requestID: "at-10",
			path:      "/first",
			userAgent: ptr("UA-First"),
			status:    ptr(200),
			createdAt: base.Add(10 * time.Second),
		},
		{
			requestID: "at-11",
			path:      "/second",
			userAgent: ptr("UA-Second"),
			status:    ptr(200),
			createdAt: base.Add(11 * time.Second),
		},
	})

	since := base.Add(10*time.Second + 500*time.Millisecond)
	until := base.Add(11*time.Second + 500*time.Millisecond)

	stats, err := ro.GetViewStatsFiltered(ctx, ViewStatsFilter{Since: since, Until: until, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	wantPages := []ViewCount{{Value: "/second", Count: 1}}
	if !slices.Equal(stats.Pages, wantPages) {
		t.Errorf("stats.Pages = %+v, want %+v", stats.Pages, wantPages)
	}

	views, err := ro.ListViews(ctx, ListViewsFilter{Since: since, Until: until, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 || views[0].RequestID != "at-11" {
		t.Errorf("ListViews = %+v, want [at-11]", views)
	}

	agents, err := ro.GetUserAgents(ctx, ViewStatsFilter{Since: since, Until: until, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	wantAgents := []ViewCount{{Value: "UA-Second", Count: 1}}
	if !slices.Equal(agents, wantAgents) {
		t.Errorf("GetUserAgents = %+v, want %+v", agents, wantAgents)
	}

	buckets, err := ro.GetViewTimeseries(ctx, ViewTimeseriesFilter{
		Since:       since,
		Until:       until,
		Granularity: GranularityMinute,
	})
	if err != nil {
		t.Fatal(err)
	}
	wantBuckets := []ViewBucket{{Bucket: base, Count: 1}}
	if !slices.Equal(buckets, wantBuckets) {
		t.Errorf("GetViewTimeseries = %+v, want %+v", buckets, wantBuckets)
	}
}

func TestListPostsWithTags(t *testing.T) {
	ctx := context.Background()
	rw, ro := seedViewsTestDB(t, nil)

	pub := PostStatusPublished
	draft := PostStatusDraft
	t1 := time.Date(2026, time.January, 10, 12, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, time.February, 10, 12, 0, 0, 0, time.UTC)

	if _, err := rw.AddPost(ctx, PostInit{
		PostMetadataInit: PostMetadataInit{
			Slug:        "first",
			Title:       "First Post",
			Description: "Desc 1",
			PublishedAt: &t1,
			Tags:        []string{"sqlite", "go"},
			Status:      &pub,
		},
		Body:     "<p>first</p>",
		BodyType: PostBodyHtml,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := rw.AddPost(ctx, PostInit{
		PostMetadataInit: PostMetadataInit{
			Slug:        "second",
			Title:       "Second Post",
			PublishedAt: &t2,
			Status:      &pub,
		},
		Body:     "<p>second</p>",
		BodyType: PostBodyHtml,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := rw.AddPost(ctx, PostInit{
		PostMetadataInit: PostMetadataInit{
			Slug:   "draft-one",
			Title:  "Draft Post",
			Tags:   []string{"wip"},
			Status: &draft,
		},
		Body:     "<p>draft</p>",
		BodyType: PostBodyHtml,
	}); err != nil {
		t.Fatal(err)
	}

	all, err := ro.ListPostsWithTags(ctx, ListPostsOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("len(all) = %d, want 3", len(all))
	}
	if all[0].Slug != "second" || len(all[0].Tags) != 0 || all[0].Tags == nil {
		t.Errorf("first result = %+v, want slug=second with non-nil empty tags", all[0])
	}
	if all[1].Slug != "first" || !slices.Equal(all[1].Tags, []string{"go", "sqlite"}) {
		t.Errorf("second result = %+v, want slug=first tags=[go sqlite]", all[1])
	}
	if all[2].Slug != "draft-one" || !slices.Equal(all[2].Tags, []string{"wip"}) {
		t.Errorf("third result = %+v, want slug=draft-one tags=[wip]", all[2])
	}

	onlyDrafts, err := ro.ListPostsWithTags(ctx, ListPostsOptions{Status: PostStatusDraft, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(onlyDrafts) != 1 || onlyDrafts[0].Slug != "draft-one" {
		t.Errorf("onlyDrafts = %+v, want [draft-one]", onlyDrafts)
	}
}
