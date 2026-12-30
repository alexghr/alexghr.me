package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alexghr/alexghr.me/internal/state"
	_ "github.com/mattn/go-sqlite3"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const testMCPToken = "test-secret-mcp-token"

type bearerRoundTripper struct {
	token string
	base  http.RoundTripper
}

func (rt bearerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	if rt.token != "" {
		clone.Header.Set("Authorization", "Bearer "+rt.token)
	}
	return rt.base.RoundTrip(clone)
}

func setupMCPTestServer(t *testing.T) (*httptest.Server, *mcp.ClientSession, time.Time) {
	t.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "mcp.sqlite3")

	rw, err := state.Open(ctx, dbPath, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := rw.Migrate(ctx); err != nil {
		rw.Close()
		t.Fatal(err)
	}

	pub := state.PostStatusPublished
	draft := state.PostStatusDraft
	archived := state.PostStatusArchived
	pubAt := time.Date(2026, time.November, 15, 9, 0, 0, 0, time.UTC)
	updAt := time.Date(2026, time.November, 20, 14, 30, 0, 0, time.UTC)

	for _, post := range []state.PostInit{
		{
			PostMetadataInit: state.PostMetadataInit{
				Slug:        "live-post",
				Title:       "Live Post",
				Description: "A published post",
				PublishedAt: &pubAt,
				UpdatedAt:   &updAt,
				Tags:        []string{"go", "mcp"},
				Status:      &pub,
			},
			Body:     "<p>live</p>",
			BodyType: state.PostBodyHtml,
		},
		{
			PostMetadataInit: state.PostMetadataInit{
				Slug:   "draft-post",
				Title:  "Draft Post",
				Tags:   []string{"notes"},
				Status: &draft,
			},
			Body:     "<p>draft</p>",
			BodyType: state.PostBodyHtml,
		},
		{
			PostMetadataInit: state.PostMetadataInit{
				Slug:        "old-post",
				Title:       "Old Post",
				PublishedAt: &pubAt,
				Status:      &archived,
			},
			Body:     "<p>old</p>",
			BodyType: state.PostBodyHtml,
		},
	} {
		if _, err := rw.AddPost(ctx, post); err != nil {
			rw.Close()
			t.Fatalf("AddPost(%q): %v", post.Slug, err)
		}
	}
	if err := rw.Close(); err != nil {
		t.Fatal(err)
	}

	base := time.Date(2026, time.December, 20, 12, 0, 0, 0, time.UTC)

	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []struct {
		reqID, path     string
		ua, ref, cc, ut any
		status          int
		createdAt       time.Time
	}{
		{"v1", "/blog/live-post/", "Mozilla/5.0", "news.ycombinator.com", "US", "hn", 200, base.Add(10 * time.Second)},
		{"v2", "/blog/live-post/", "Mozilla/5.0", "news.ycombinator.com", "GB", "hn", 200, base.Add(35 * time.Second)},
		{"v3", "/blog/live-post/", "ClaudeBot/1.0", nil, nil, nil, 200, base.Add(5 * time.Minute)},
		{"v4", "/missing/", "ClaudeBot/1.0", "bad.referrer", "US", "newsletter", 404, base.Add(1*time.Hour + 10*time.Minute)},
		{"v5", "/", "curl/8.0", nil, "DE", "rss", 200, base.Add(25 * time.Hour)},
	} {
		if _, err := rawDB.ExecContext(ctx,
			`INSERT INTO views(request_id, path, user_agent, referrer, country, utm_source, status, created_at)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?)`,
			v.reqID, v.path, v.ua, v.ref, v.cc, v.ut, v.status, v.createdAt.UTC().Format(time.RFC3339),
		); err != nil {
			rawDB.Close()
			t.Fatalf("insert view %q: %v", v.reqID, err)
		}
	}
	for _, rd := range []struct {
		reqID, path     string
		ua, ref, cc, ut any
		readTimeMS      int
		scrollPercent   int
		createdAt       time.Time
	}{
		{"rd1", "/blog/live-post/", "Mozilla/5.0", "news.ycombinator.com", "US", "hn", 10000, 60, base.Add(15 * time.Second)},
		{"rd2", "/blog/live-post/", "Mozilla/5.0", "news.ycombinator.com", "GB", "hn", 30000, 100, base.Add(45 * time.Second)},
		{"rd3", "/blog/live-post/", "Safari/605", nil, nil, nil, 20000, 80, base.Add(5 * time.Minute)},
		{"rd4", "/", "Firefox/130", nil, "DE", "rss", 8000, 25, base.Add(25 * time.Hour)},
	} {
		if _, err := rawDB.ExecContext(ctx,
			`INSERT INTO reads(request_id, path, user_agent, referrer, country, utm_source, read_time_ms, scroll_percent, created_at)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			rd.reqID, rd.path, rd.ua, rd.ref, rd.cc, rd.ut, rd.readTimeMS, rd.scrollPercent, rd.createdAt.UTC().Format(time.RFC3339),
		); err != nil {
			rawDB.Close()
			t.Fatalf("insert read %q: %v", rd.reqID, err)
		}
	}
	if err := rawDB.Close(); err != nil {
		t.Fatal(err)
	}

	ro, err := state.Open(ctx, dbPath, 4, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ro.Close() })

	h, err := NewMCPHandler(ro, testMCPToken)
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	httpClient := &http.Client{
		Transport: bearerRoundTripper{
			token: testMCPToken,
			base:  srv.Client().Transport,
		},
	}
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             srv.URL,
		HTTPClient:           httpClient,
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatalf("connect MCP client: %v", err)
	}
	t.Cleanup(func() { session.Close() })

	return srv, session, base
}

func decodeStructured[T any](t *testing.T, res *mcp.CallToolResult) T {
	t.Helper()
	if res.IsError {
		t.Fatalf("unexpected tool error: %+v", res.Content)
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshal structured content: %v", err)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal structured content into %T: %v\nraw: %s", out, err, raw)
	}
	return out
}

func assertToolError(t *testing.T, ctx context.Context, session *mcp.ClientSession, toolName string, args map[string]any) {
	t.Helper()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      toolName,
		Arguments: args,
	})
	if err != nil {
		t.Fatalf("protocol error: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected IsError=true for %s(%v), got %+v", toolName, args, res.StructuredContent)
	}
}

func assertStatsValidationErrors(t *testing.T, ctx context.Context, session *mcp.ClientSession, toolName string, base time.Time) {
	t.Helper()
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"until before since", map[string]any{
			"since": base.Add(time.Hour).Format(time.RFC3339),
			"until": base.Format(time.RFC3339),
		}},
		{"range exceeds 90 days", map[string]any{
			"since": base.Format(time.RFC3339),
			"until": base.Add(91 * 24 * time.Hour).Format(time.RFC3339),
		}},
		{"non-positive limit", map[string]any{
			"since": base.Format(time.RFC3339),
			"until": base.Add(time.Hour).Format(time.RFC3339),
			"limit": 0,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertToolError(t, ctx, session, toolName, tc.args)
		})
	}
}

func assertTimeseriesValidationErrors(t *testing.T, ctx context.Context, session *mcp.ClientSession, toolName string, base time.Time) {
	t.Helper()
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"invalid granularity", map[string]any{
			"since":       base.Format(time.RFC3339),
			"until":       base.Add(time.Hour).Format(time.RFC3339),
			"granularity": "week",
		}},
		{"minute exceeds 48h", map[string]any{
			"since":       base.Format(time.RFC3339),
			"until":       base.Add(49 * time.Hour).Format(time.RFC3339),
			"granularity": "minute",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertToolError(t, ctx, session, toolName, tc.args)
		})
	}
}

func TestNewMCPHandlerValidation(t *testing.T) {
	if _, err := NewMCPHandler(nil, testMCPToken); err == nil {
		t.Fatal("expected error for nil store")
	}

	dbPath := filepath.Join(t.TempDir(), "empty.sqlite3")
	rw, err := state.Open(context.Background(), dbPath, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	defer rw.Close()

	if _, err := NewMCPHandler(rw, ""); err == nil {
		t.Fatal("expected error for empty token")
	}
}

func TestMCPAuthAndHeaders(t *testing.T) {
	srv, _, _ := setupMCPTestServer(t)

	for _, tc := range []struct {
		name string
		auth string
	}{
		{"missing auth", ""},
		{"wrong scheme", "Basic dXNlcjpwYXNz"},
		{"wrong token", "Bearer wrong-token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			if tc.auth != "" {
				req.Header.Set("Authorization", tc.auth)
			}
			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()

			if resp.StatusCode != http.StatusUnauthorized {
				t.Errorf("status = %d, want 401", resp.StatusCode)
			}
			if got := resp.Header.Get("WWW-Authenticate"); got != "Bearer" {
				t.Errorf("WWW-Authenticate = %q, want Bearer", got)
			}
			if got := resp.Header.Get("Cache-Control"); got != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", got)
			}
			if got := resp.Header.Get("X-Robots-Tag"); got != "noindex, nofollow" {
				t.Errorf("X-Robots-Tag = %q, want noindex, nofollow", got)
			}
		})
	}

	t.Run("untrusted origin rejected with 403", func(t *testing.T) {
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_posts","arguments":{}}}`
		req, err := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+testMCPToken)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Origin", "https://other.example")

		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()

		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("status = %d, want 403", resp.StatusCode)
		}
		if got := resp.Header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", got)
		}
		if got := resp.Header.Get("X-Robots-Tag"); got != "noindex, nofollow" {
			t.Errorf("X-Robots-Tag = %q, want noindex, nofollow", got)
		}
	})

	t.Run("lowercase bearer scheme and no-store on successful tool call", func(t *testing.T) {
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_posts","arguments":{}}}`
		req, err := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "bearer "+testMCPToken)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")

		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			t.Errorf("status = %d, want 200", resp.StatusCode)
		}
		if got := resp.Header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", got)
		}
		if got := resp.Header.Get("X-Robots-Tag"); got != "noindex, nofollow" {
			t.Errorf("X-Robots-Tag = %q, want noindex, nofollow", got)
		}
	})
}

func TestMCPListToolsReadOnly(t *testing.T) {
	_, session, _ := setupMCPTestServer(t)

	res, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}

	gotNames := make([]string, 0, len(res.Tools))
	for _, tool := range res.Tools {
		gotNames = append(gotNames, tool.Name)
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Errorf("tool %q missing ReadOnlyHint=true", tool.Name)
		}
	}
	slices.Sort(gotNames)

	wantNames := []string{
		"get_read_stats",
		"get_read_timeseries",
		"get_user_agents",
		"get_view_stats",
		"get_view_timeseries",
		"list_posts",
		"list_reads",
		"list_views",
	}
	if !slices.Equal(gotNames, wantNames) {
		t.Fatalf("tools = %v, want %v", gotNames, wantNames)
	}
}

func TestMCPGetViewStats(t *testing.T) {
	ctx := context.Background()
	_, session, base := setupMCPTestServer(t)

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "get_view_stats",
		Arguments: map[string]any{
			"since": base.Format(time.RFC3339),
			"until": base.Add(48 * time.Hour).Format(time.RFC3339),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	out := decodeStructured[GetViewStatsOutput](t, res)
	if len(out.Pages) != 2 || out.Pages[0].Value != "/blog/live-post/" || out.Pages[0].Count != 3 {
		t.Errorf("unexpected Pages: %+v", out.Pages)
	}
	wantUTMSources := []state.ViewCount{
		{Value: "hn", Count: 2},
		{Value: "", Count: 1},
		{Value: "rss", Count: 1},
	}
	if !slices.Equal(out.UTMSources, wantUTMSources) {
		t.Errorf("UTMSources = %+v, want %+v", out.UTMSources, wantUTMSources)
	}
	if len(out.Errors) != 1 || out.Errors[0].Value != "/missing/" {
		t.Errorf("unexpected Errors: %+v", out.Errors)
	}

	// Validation errors should return IsError=true.
	assertStatsValidationErrors(t, ctx, session, "get_view_stats", base)
}

func TestMCPGetViewTimeseries(t *testing.T) {
	ctx := context.Background()
	_, session, base := setupMCPTestServer(t)

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "get_view_timeseries",
		Arguments: map[string]any{
			"since":       base.Format(time.RFC3339),
			"until":       base.Add(30 * time.Minute).Format(time.RFC3339),
			"granularity": "minute",
			"path":        "/blog/live-post/",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	out := decodeStructured[GetViewTimeseriesOutput](t, res)
	if out.Granularity != "minute" {
		t.Errorf("Granularity = %q, want minute", out.Granularity)
	}
	wantBuckets := []state.ViewBucket{
		{Bucket: base, Count: 2},
		{Bucket: base.Add(5 * time.Minute), Count: 1},
	}
	if !slices.Equal(out.Buckets, wantBuckets) {
		t.Errorf("Buckets = %+v, want %+v", out.Buckets, wantBuckets)
	}

	// Day granularity filtered by status=404.
	res404, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "get_view_timeseries",
		Arguments: map[string]any{
			"since":       base.Format(time.RFC3339),
			"until":       base.Add(48 * time.Hour).Format(time.RFC3339),
			"granularity": "day",
			"status":      404,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	out404 := decodeStructured[GetViewTimeseriesOutput](t, res404)
	wantDay := []state.ViewBucket{
		{Bucket: time.Date(2026, time.December, 20, 0, 0, 0, 0, time.UTC), Count: 1},
	}
	if !slices.Equal(out404.Buckets, wantDay) {
		t.Errorf("404 day Buckets = %+v, want %+v", out404.Buckets, wantDay)
	}

	// Minute granularity rejects >48h ranges; invalid granularity rejected.
	assertTimeseriesValidationErrors(t, ctx, session, "get_view_timeseries", base)
}

func TestMCPGetUserAgents(t *testing.T) {
	ctx := context.Background()
	_, session, base := setupMCPTestServer(t)

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "get_user_agents",
		Arguments: map[string]any{
			"since": base.Format(time.RFC3339),
			"until": base.Add(48 * time.Hour).Format(time.RFC3339),
			"limit": 2,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	out := decodeStructured[GetUserAgentsOutput](t, res)
	want := []state.ViewCount{
		{Value: "ClaudeBot/1.0", Count: 2},
		{Value: "Mozilla/5.0", Count: 2},
	}
	if !slices.Equal(out.UserAgents, want) {
		t.Errorf("UserAgents = %+v, want %+v", out.UserAgents, want)
	}
}

func TestMCPListViews(t *testing.T) {
	ctx := context.Background()
	_, session, base := setupMCPTestServer(t)

	// Truncation check.
	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "list_views",
		Arguments: map[string]any{
			"since": base.Format(time.RFC3339),
			"until": base.Add(48 * time.Hour).Format(time.RFC3339),
			"limit": 2,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	out := decodeStructured[ListViewsOutput](t, res)
	if len(out.Views) != 2 || !out.Truncated {
		t.Fatalf("got %d views (truncated=%v), want 2 (truncated=true)", len(out.Views), out.Truncated)
	}
	if out.Views[0].RequestID != "v5" || out.Views[0].UTMSource != "rss" || out.Views[1].RequestID != "v4" || out.Views[1].UTMSource != "newsletter" {
		t.Errorf("unexpected view order or utm_source: %+v", out.Views)
	}

	// Filter by referrer, country, utm_source, path, status.
	filteredRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "list_views",
		Arguments: map[string]any{
			"since":      base.Format(time.RFC3339),
			"until":      base.Add(48 * time.Hour).Format(time.RFC3339),
			"path":       "/blog/live-post/",
			"referrer":   "news.ycombinator.com",
			"country":    "GB",
			"utm_source": "hn",
			"status":     200,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	filtered := decodeStructured[ListViewsOutput](t, filteredRes)
	if filtered.Truncated || len(filtered.Views) != 1 || filtered.Views[0].RequestID != "v2" || filtered.Views[0].UTMSource != "hn" {
		t.Errorf("filtered = %+v, want single view v2 with utm_source=hn (truncated=false)", filtered)
	}

	// Empty referrer/country/utm_source matches NULL columns.
	emptyRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "list_views",
		Arguments: map[string]any{
			"since":      base.Format(time.RFC3339),
			"until":      base.Add(48 * time.Hour).Format(time.RFC3339),
			"referrer":   "",
			"country":    "",
			"utm_source": "",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	emptyOut := decodeStructured[ListViewsOutput](t, emptyRes)
	if len(emptyOut.Views) != 1 || emptyOut.Views[0].RequestID != "v3" || emptyOut.Views[0].UTMSource != "" {
		t.Errorf("empty referrer/country/utm_source views = %+v, want [v3]", emptyOut.Views)
	}
}

func TestMCPListPosts(t *testing.T) {
	ctx := context.Background()
	_, session, _ := setupMCPTestServer(t)

	// No arguments returns all posts with tags and dates.
	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "list_posts",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	out := decodeStructured[ListPostsOutput](t, res)
	if out.Truncated || len(out.Posts) != 3 {
		t.Fatalf("got %d posts (truncated=%v), want 3 (truncated=false)", len(out.Posts), out.Truncated)
	}

	bySlug := make(map[string]PostMetadataOutput, len(out.Posts))
	for _, p := range out.Posts {
		bySlug[p.Slug] = p
	}

	live := bySlug["live-post"]
	if live.Title != "Live Post" || live.Description != "A published post" || live.Status != state.PostStatusPublished {
		t.Errorf("unexpected live post: %+v", live)
	}
	if !slices.Equal(live.Tags, []string{"go", "mcp"}) {
		t.Errorf("live post tags = %v, want [go mcp]", live.Tags)
	}
	if live.PublishedAt == nil || live.UpdatedAt == nil {
		t.Errorf("expected published_at and updated_at on live post: %+v", live)
	}

	draft := bySlug["draft-post"]
	if draft.Status != state.PostStatusDraft || draft.PublishedAt != nil || draft.UpdatedAt != nil {
		t.Errorf("unexpected draft post: %+v", draft)
	}
	if !slices.Equal(draft.Tags, []string{"notes"}) {
		t.Errorf("draft post tags = %v, want [notes]", draft.Tags)
	}

	// Filter by status.
	pubRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "list_posts",
		Arguments: map[string]any{
			"status": "published",
			"limit":  1,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	pubOut := decodeStructured[ListPostsOutput](t, pubRes)
	if pubOut.Truncated || len(pubOut.Posts) != 1 || pubOut.Posts[0].Slug != "live-post" {
		t.Errorf("published posts = %+v, want [live-post]", pubOut)
	}

	// Invalid status returns tool error.
	assertToolError(t, ctx, session, "list_posts", map[string]any{
		"status": "deleted",
	})
}

func TestMCPGetReadStats(t *testing.T) {
	ctx := context.Background()
	_, session, base := setupMCPTestServer(t)

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "get_read_stats",
		Arguments: map[string]any{
			"since": base.Format(time.RFC3339),
			"until": base.Add(48 * time.Hour).Format(time.RFC3339),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	out := decodeStructured[GetReadStatsOutput](t, res)
	if out.TotalReads != 4 || out.AvgReadTimeMS != 17000 || out.MinReadTimeMS != 8000 || out.MaxReadTimeMS != 30000 || out.AvgScrollPercent != 66.25 {
		t.Errorf("unexpected summary: %+v", out)
	}
	if len(out.Pages) != 2 || out.Pages[0].Value != "/blog/live-post/" || out.Pages[0].Count != 3 || out.Pages[0].AvgReadTimeMS != 20000 || out.Pages[0].AvgScrollPercent != 80 {
		t.Errorf("unexpected Pages: %+v", out.Pages)
	}
	wantUTMSources := []state.ReadGroupStats{
		{Value: "hn", Count: 2, AvgReadTimeMS: 20000, AvgScrollPercent: 80},
		{Value: "", Count: 1, AvgReadTimeMS: 20000, AvgScrollPercent: 80},
		{Value: "rss", Count: 1, AvgReadTimeMS: 8000, AvgScrollPercent: 25},
	}
	if !slices.Equal(out.UTMSources, wantUTMSources) {
		t.Errorf("UTMSources = %+v, want %+v", out.UTMSources, wantUTMSources)
	}

	// Filter by path.
	filteredRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "get_read_stats",
		Arguments: map[string]any{
			"since": base.Format(time.RFC3339),
			"until": base.Add(48 * time.Hour).Format(time.RFC3339),
			"path":  "/blog/live-post/",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	filtered := decodeStructured[GetReadStatsOutput](t, filteredRes)
	if filtered.TotalReads != 3 || filtered.MinReadTimeMS != 10000 || filtered.MaxReadTimeMS != 30000 {
		t.Errorf("unexpected filtered stats: %+v", filtered)
	}
	wantFilteredUTMSources := []state.ReadGroupStats{
		{Value: "hn", Count: 2, AvgReadTimeMS: 20000, AvgScrollPercent: 80},
		{Value: "", Count: 1, AvgReadTimeMS: 20000, AvgScrollPercent: 80},
	}
	if !slices.Equal(filtered.UTMSources, wantFilteredUTMSources) {
		t.Errorf("filtered UTMSources = %+v, want %+v", filtered.UTMSources, wantFilteredUTMSources)
	}

	assertStatsValidationErrors(t, ctx, session, "get_read_stats", base)
}

func TestMCPGetReadTimeseries(t *testing.T) {
	ctx := context.Background()
	_, session, base := setupMCPTestServer(t)

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "get_read_timeseries",
		Arguments: map[string]any{
			"since":       base.Format(time.RFC3339),
			"until":       base.Add(30 * time.Minute).Format(time.RFC3339),
			"granularity": "minute",
			"path":        "/blog/live-post/",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	out := decodeStructured[GetReadTimeseriesOutput](t, res)
	if out.Granularity != "minute" {
		t.Errorf("Granularity = %q, want minute", out.Granularity)
	}
	wantBuckets := []state.ReadBucket{
		{Bucket: base, Count: 2, AvgReadTimeMS: 20000, AvgScrollPercent: 80},
		{Bucket: base.Add(5 * time.Minute), Count: 1, AvgReadTimeMS: 20000, AvgScrollPercent: 80},
	}
	if !slices.Equal(out.Buckets, wantBuckets) {
		t.Errorf("Buckets = %+v, want %+v", out.Buckets, wantBuckets)
	}

	// Day granularity across all paths.
	dayRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "get_read_timeseries",
		Arguments: map[string]any{
			"since":       base.Format(time.RFC3339),
			"until":       base.Add(48 * time.Hour).Format(time.RFC3339),
			"granularity": "day",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	dayOut := decodeStructured[GetReadTimeseriesOutput](t, dayRes)
	wantDay := []state.ReadBucket{
		{Bucket: time.Date(2026, time.December, 20, 0, 0, 0, 0, time.UTC), Count: 3, AvgReadTimeMS: 20000, AvgScrollPercent: 80},
		{Bucket: time.Date(2026, time.December, 21, 0, 0, 0, 0, time.UTC), Count: 1, AvgReadTimeMS: 8000, AvgScrollPercent: 25},
	}
	if !slices.Equal(dayOut.Buckets, wantDay) {
		t.Errorf("day Buckets = %+v, want %+v", dayOut.Buckets, wantDay)
	}

	assertTimeseriesValidationErrors(t, ctx, session, "get_read_timeseries", base)
}

func TestMCPListReads(t *testing.T) {
	ctx := context.Background()
	_, session, base := setupMCPTestServer(t)

	// Truncation check.
	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "list_reads",
		Arguments: map[string]any{
			"since": base.Format(time.RFC3339),
			"until": base.Add(48 * time.Hour).Format(time.RFC3339),
			"limit": 2,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	out := decodeStructured[ListReadsOutput](t, res)
	if len(out.Reads) != 2 || !out.Truncated {
		t.Fatalf("got %d reads (truncated=%v), want 2 (truncated=true)", len(out.Reads), out.Truncated)
	}
	if out.Reads[0].RequestID != "rd4" || out.Reads[0].UTMSource != "rss" || out.Reads[1].RequestID != "rd3" || out.Reads[1].UTMSource != "" {
		t.Errorf("unexpected read order or utm_source: %+v", out.Reads)
	}

	// Filter by path, referrer, country, utm_source, min_read_time_ms, min_scroll_percent.
	filteredRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "list_reads",
		Arguments: map[string]any{
			"since":              base.Format(time.RFC3339),
			"until":              base.Add(48 * time.Hour).Format(time.RFC3339),
			"path":               "/blog/live-post/",
			"referrer":           "news.ycombinator.com",
			"country":            "GB",
			"utm_source":         "hn",
			"min_read_time_ms":   20000,
			"min_scroll_percent": 90,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	filtered := decodeStructured[ListReadsOutput](t, filteredRes)
	if filtered.Truncated || len(filtered.Reads) != 1 || filtered.Reads[0].RequestID != "rd2" || filtered.Reads[0].UTMSource != "hn" {
		t.Errorf("filtered = %+v, want single read rd2 with utm_source=hn (truncated=false)", filtered)
	}

	// Empty referrer/country/utm_source matches NULL columns.
	emptyRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "list_reads",
		Arguments: map[string]any{
			"since":      base.Format(time.RFC3339),
			"until":      base.Add(48 * time.Hour).Format(time.RFC3339),
			"referrer":   "",
			"country":    "",
			"utm_source": "",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	emptyOut := decodeStructured[ListReadsOutput](t, emptyRes)
	if len(emptyOut.Reads) != 1 || emptyOut.Reads[0].RequestID != "rd3" || emptyOut.Reads[0].UTMSource != "" {
		t.Errorf("empty referrer/country/utm_source reads = %+v, want [rd3]", emptyOut.Reads)
	}

	// Validation errors.
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"negative min_read_time_ms", map[string]any{
			"since":            base.Format(time.RFC3339),
			"until":            base.Add(time.Hour).Format(time.RFC3339),
			"min_read_time_ms": -1,
		}},
		{"negative min_scroll_percent", map[string]any{
			"since":              base.Format(time.RFC3339),
			"until":              base.Add(time.Hour).Format(time.RFC3339),
			"min_scroll_percent": -5,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertToolError(t, ctx, session, "list_reads", tc.args)
		})
	}
}
