package agent

import (
	"context"
	"crypto/subtle"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/alexghr/alexghr.me/internal/config"
	"github.com/alexghr/alexghr.me/internal/state"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultStatsLimit     = 10
	defaultListLimit      = 50
	defaultListPostsLimit = 200
	maxLimit              = 200
	maxTimeRange          = 90 * 24 * time.Hour
	maxMinuteTimeRange    = 48 * time.Hour
	queryTimeout          = 5 * time.Second
)

type handler struct {
	store *state.Store
}

func NewMCPHandler(store *state.Store, token string) (http.Handler, error) {
	if store == nil {
		return nil, fmt.Errorf("missing store")
	}
	if token == "" {
		return nil, fmt.Errorf("missing MCP bearer token")
	}

	h := &handler{
		store: store,
	}

	s := mcp.NewServer(&mcp.Implementation{Name: "alexghr.me", Version: config.Version}, nil)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_view_stats",
		Description: "Get aggregated view statistics (top pages, referrers, countries, UTM sources, HTTP status totals, and 4xx/5xx errors) for a time range, optionally filtered by path or status code.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, h.GetViewStats)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_view_timeseries",
		Description: "Get view counts bucketed by minute, hour, or day for a time range, optionally filtered by path or HTTP status code.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, h.GetViewTimeseries)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_user_agents",
		Description: "Get top User-Agent strings by view count for a time range, optionally filtered by path or HTTP status code.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, h.GetUserAgents)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_views",
		Description: "List filtered raw page view rows (newest first, capped at 200) for a time range, optionally filtered by path, referrer, country, UTM source, or HTTP status code.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, h.ListViews)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_read_stats",
		Description: "Get aggregated read-tracking statistics (total reads, read time and scroll percentage summaries, and top pages, referrers, countries, and UTM sources with average read time and scroll percentage) for a time range, optionally filtered by path.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, h.GetReadStats)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_read_timeseries",
		Description: "Get read counts and average read duration and scroll percentage bucketed by minute, hour, or day for a time range, optionally filtered by path.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, h.GetReadTimeseries)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_reads",
		Description: "List filtered raw read-tracking rows (newest first, capped at 200) for a time range, optionally filtered by path, referrer, country, UTM source, minimum read duration, or minimum scroll percentage.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, h.ListReads)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_posts",
		Description: "List site posts with slugs, titles, descriptions, status, tags, and created/published/updated timestamps, optionally filtered by status.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, h.ListPosts)

	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return s
	}, &mcp.StreamableHTTPOptions{
		JSONResponse: true,
		Stateless:    true,
	})

	return bearerAuth(token, mcpHandler), nil
}

type noStoreResponseWriter struct {
	http.ResponseWriter
	wroteHeader bool
}

func (w *noStoreResponseWriter) enforceHeaders() {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
}

func (w *noStoreResponseWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.wroteHeader = true
		w.enforceHeaders()
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *noStoreResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

func (w *noStoreResponseWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *noStoreResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func bearerAuth(token string, next http.Handler) http.Handler {
	expected := []byte(token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nw := &noStoreResponseWriter{ResponseWriter: w}

		if r.Header.Get("Origin") != "" {
			http.Error(nw, "forbidden origin", http.StatusForbidden)
			return
		}

		scheme, got, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || subtle.ConstantTimeCompare([]byte(got), expected) != 1 {
			nw.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(nw, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(nw, r)
	})
}

func resolveTimeRange(since time.Time, until *time.Time, maxRange time.Duration) (time.Time, time.Time, error) {
	if since.IsZero() {
		return time.Time{}, time.Time{}, fmt.Errorf("since is required")
	}

	s := since.UTC()
	u := time.Now().UTC()
	if until != nil {
		u = until.UTC()
	}

	if !u.After(s) {
		return time.Time{}, time.Time{}, fmt.Errorf("until must be after since")
	}
	if u.Sub(s) > maxRange {
		if maxRange < 72*time.Hour {
			return time.Time{}, time.Time{}, fmt.Errorf("time range exceeds maximum of %d hours", int(maxRange/time.Hour))
		}
		return time.Time{}, time.Time{}, fmt.Errorf("time range exceeds maximum of %d days", int(maxRange/(24*time.Hour)))
	}

	return s, u, nil
}

func resolveLimit(input *int, defaultLimit, capLimit int) (int, error) {
	if input == nil {
		return defaultLimit, nil
	}
	if *input <= 0 {
		return 0, fmt.Errorf("limit must be positive")
	}
	return min(*input, capLimit), nil
}

func resolveTimeseriesRange(since time.Time, until *time.Time, rawGranularity string) (time.Time, time.Time, state.Granularity, error) {
	granularity := state.Granularity(rawGranularity)
	if !granularity.Valid() {
		return time.Time{}, time.Time{}, "", fmt.Errorf("invalid granularity %q: must be minute, hour, or day", rawGranularity)
	}

	maxRange := maxTimeRange
	if granularity == state.GranularityMinute {
		maxRange = maxMinuteTimeRange
	}

	s, u, err := resolveTimeRange(since, until, maxRange)
	if err != nil {
		return time.Time{}, time.Time{}, "", err
	}
	return s, u, granularity, nil
}

func truncate[T any](items []T, limit int) ([]T, bool) {
	if len(items) > limit {
		return items[:limit], true
	}
	return items, false
}

type GetViewStatsInput struct {
	Since  time.Time  `json:"since" jsonschema:"RFC3339 lower bound of the time range (inclusive)"`
	Until  *time.Time `json:"until,omitempty" jsonschema:"RFC3339 upper bound of the time range (exclusive); defaults to now"`
	Path   *string    `json:"path,omitempty" jsonschema:"optional exact path filter (e.g. /blog/my-post/)"`
	Status *int       `json:"status,omitempty" jsonschema:"optional HTTP status code filter (e.g. 200, 404)"`
	Limit  *int       `json:"limit,omitempty" jsonschema:"maximum rows per category (default 10, max 200)"`
}

type GetViewStatsOutput struct {
	Since      time.Time           `json:"since"`
	Until      time.Time           `json:"until"`
	Pages      []state.ViewCount   `json:"pages"`
	Referrers  []state.ViewCount   `json:"referrers"`
	Countries  []state.ViewCount   `json:"countries"`
	UTMSources []state.ViewCount   `json:"utm_sources"`
	Errors     []state.ViewCount   `json:"errors"`
	Statuses   []state.StatusCount `json:"statuses"`
}

func (h *handler) GetViewStats(ctx context.Context, r *mcp.CallToolRequest, input GetViewStatsInput) (
	*mcp.CallToolResult,
	GetViewStatsOutput,
	error,
) {
	since, until, err := resolveTimeRange(input.Since, input.Until, maxTimeRange)
	if err != nil {
		return nil, GetViewStatsOutput{}, err
	}

	limit, err := resolveLimit(input.Limit, defaultStatsLimit, maxLimit)
	if err != nil {
		return nil, GetViewStatsOutput{}, err
	}

	queryCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	stats, err := h.store.GetViewStatsFiltered(queryCtx, state.ViewStatsFilter{
		Since:  since,
		Until:  until,
		Path:   input.Path,
		Status: input.Status,
		Limit:  limit,
	})
	if err != nil {
		return nil, GetViewStatsOutput{}, err
	}

	return nil, GetViewStatsOutput{
		Since:      since,
		Until:      until,
		Pages:      stats.Pages,
		Referrers:  stats.Referrers,
		Countries:  stats.Countries,
		UTMSources: stats.UTMSources,
		Errors:     stats.Errors,
		Statuses:   stats.Statuses,
	}, nil
}

type GetViewTimeseriesInput struct {
	Since       time.Time  `json:"since" jsonschema:"RFC3339 lower bound of the time range (inclusive)"`
	Until       *time.Time `json:"until,omitempty" jsonschema:"RFC3339 upper bound of the time range (exclusive); defaults to now"`
	Granularity string     `json:"granularity" jsonschema:"bucket size: minute (max 48h range), hour, or day"`
	Path        *string    `json:"path,omitempty" jsonschema:"optional exact path filter (e.g. /blog/my-post/)"`
	Status      *int       `json:"status,omitempty" jsonschema:"optional HTTP status code filter (e.g. 200, 404)"`
}

type GetViewTimeseriesOutput struct {
	Since       time.Time          `json:"since"`
	Until       time.Time          `json:"until"`
	Granularity string             `json:"granularity"`
	Buckets     []state.ViewBucket `json:"buckets"`
}

func (h *handler) GetViewTimeseries(ctx context.Context, r *mcp.CallToolRequest, input GetViewTimeseriesInput) (
	*mcp.CallToolResult,
	GetViewTimeseriesOutput,
	error,
) {
	since, until, granularity, err := resolveTimeseriesRange(input.Since, input.Until, input.Granularity)
	if err != nil {
		return nil, GetViewTimeseriesOutput{}, err
	}

	queryCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	buckets, err := h.store.GetViewTimeseries(queryCtx, state.ViewTimeseriesFilter{
		Since:       since,
		Until:       until,
		Granularity: granularity,
		Path:        input.Path,
		Status:      input.Status,
	})
	if err != nil {
		return nil, GetViewTimeseriesOutput{}, err
	}

	return nil, GetViewTimeseriesOutput{
		Since:       since,
		Until:       until,
		Granularity: string(granularity),
		Buckets:     buckets,
	}, nil
}

type GetUserAgentsInput struct {
	Since  time.Time  `json:"since" jsonschema:"RFC3339 lower bound of the time range (inclusive)"`
	Until  *time.Time `json:"until,omitempty" jsonschema:"RFC3339 upper bound of the time range (exclusive); defaults to now"`
	Path   *string    `json:"path,omitempty" jsonschema:"optional exact path filter (e.g. /blog/my-post/)"`
	Status *int       `json:"status,omitempty" jsonschema:"optional HTTP status code filter (e.g. 200, 404)"`
	Limit  *int       `json:"limit,omitempty" jsonschema:"maximum rows to return (default 10, max 200)"`
}

type GetUserAgentsOutput struct {
	Since      time.Time         `json:"since"`
	Until      time.Time         `json:"until"`
	UserAgents []state.ViewCount `json:"user_agents"`
}

func (h *handler) GetUserAgents(ctx context.Context, r *mcp.CallToolRequest, input GetUserAgentsInput) (
	*mcp.CallToolResult,
	GetUserAgentsOutput,
	error,
) {
	since, until, err := resolveTimeRange(input.Since, input.Until, maxTimeRange)
	if err != nil {
		return nil, GetUserAgentsOutput{}, err
	}

	limit, err := resolveLimit(input.Limit, defaultStatsLimit, maxLimit)
	if err != nil {
		return nil, GetUserAgentsOutput{}, err
	}

	queryCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	agents, err := h.store.GetUserAgents(queryCtx, state.ViewStatsFilter{
		Since:  since,
		Until:  until,
		Path:   input.Path,
		Status: input.Status,
		Limit:  limit,
	})
	if err != nil {
		return nil, GetUserAgentsOutput{}, err
	}

	return nil, GetUserAgentsOutput{
		Since:      since,
		Until:      until,
		UserAgents: agents,
	}, nil
}

type ListViewsInput struct {
	Since     time.Time  `json:"since" jsonschema:"RFC3339 lower bound of the time range (inclusive)"`
	Until     *time.Time `json:"until,omitempty" jsonschema:"RFC3339 upper bound of the time range (exclusive); defaults to now"`
	Path      *string    `json:"path,omitempty" jsonschema:"optional exact path filter (e.g. /blog/my-post/)"`
	Referrer  *string    `json:"referrer,omitempty" jsonschema:"optional exact referrer hostname filter (empty string matches direct/missing referrer)"`
	Country   *string    `json:"country,omitempty" jsonschema:"optional 2-letter ISO country code filter (empty string matches missing country)"`
	UTMSource *string    `json:"utm_source,omitempty" jsonschema:"optional exact utm_source filter (empty string matches missing utm_source)"`
	Status    *int       `json:"status,omitempty" jsonschema:"optional HTTP status code filter (e.g. 200, 404)"`
	Limit     *int       `json:"limit,omitempty" jsonschema:"maximum rows to return (default 50, max 200)"`
}

type ListViewsOutput struct {
	Since     time.Time          `json:"since"`
	Until     time.Time          `json:"until"`
	Views     []state.ViewRecord `json:"views"`
	Truncated bool               `json:"truncated"`
}

func (h *handler) ListViews(ctx context.Context, r *mcp.CallToolRequest, input ListViewsInput) (
	*mcp.CallToolResult,
	ListViewsOutput,
	error,
) {
	since, until, err := resolveTimeRange(input.Since, input.Until, maxTimeRange)
	if err != nil {
		return nil, ListViewsOutput{}, err
	}

	limit, err := resolveLimit(input.Limit, defaultListLimit, maxLimit)
	if err != nil {
		return nil, ListViewsOutput{}, err
	}

	queryCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	views, err := h.store.ListViews(queryCtx, state.ListViewsFilter{
		Since:     since,
		Until:     until,
		Path:      input.Path,
		Referrer:  input.Referrer,
		Country:   input.Country,
		UTMSource: input.UTMSource,
		Status:    input.Status,
		Limit:     limit + 1,
	})
	if err != nil {
		return nil, ListViewsOutput{}, err
	}

	views, truncated := truncate(views, limit)

	return nil, ListViewsOutput{
		Since:     since,
		Until:     until,
		Views:     views,
		Truncated: truncated,
	}, nil
}

type GetReadStatsInput struct {
	Since time.Time  `json:"since" jsonschema:"RFC3339 lower bound of the time range (inclusive)"`
	Until *time.Time `json:"until,omitempty" jsonschema:"RFC3339 upper bound of the time range (exclusive); defaults to now"`
	Path  *string    `json:"path,omitempty" jsonschema:"optional exact path filter (e.g. /blog/my-post/)"`
	Limit *int       `json:"limit,omitempty" jsonschema:"maximum rows per category (default 10, max 200)"`
}

type GetReadStatsOutput struct {
	Since            time.Time              `json:"since"`
	Until            time.Time              `json:"until"`
	TotalReads       int                    `json:"total_reads"`
	AvgReadTimeMS    float64                `json:"avg_read_time_ms"`
	MinReadTimeMS    int                    `json:"min_read_time_ms"`
	MaxReadTimeMS    int                    `json:"max_read_time_ms"`
	AvgScrollPercent float64                `json:"avg_scroll_percent"`
	Pages            []state.ReadGroupStats `json:"pages"`
	Referrers        []state.ReadGroupStats `json:"referrers"`
	Countries        []state.ReadGroupStats `json:"countries"`
	UTMSources       []state.ReadGroupStats `json:"utm_sources"`
}

func (h *handler) GetReadStats(ctx context.Context, r *mcp.CallToolRequest, input GetReadStatsInput) (
	*mcp.CallToolResult,
	GetReadStatsOutput,
	error,
) {
	since, until, err := resolveTimeRange(input.Since, input.Until, maxTimeRange)
	if err != nil {
		return nil, GetReadStatsOutput{}, err
	}

	limit, err := resolveLimit(input.Limit, defaultStatsLimit, maxLimit)
	if err != nil {
		return nil, GetReadStatsOutput{}, err
	}

	queryCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	stats, err := h.store.GetReadStatsFiltered(queryCtx, state.ReadStatsFilter{
		Since: since,
		Until: until,
		Path:  input.Path,
		Limit: limit,
	})
	if err != nil {
		return nil, GetReadStatsOutput{}, err
	}

	return nil, GetReadStatsOutput{
		Since:            since,
		Until:            until,
		TotalReads:       stats.TotalReads,
		AvgReadTimeMS:    stats.AvgReadTimeMS,
		MinReadTimeMS:    stats.MinReadTimeMS,
		MaxReadTimeMS:    stats.MaxReadTimeMS,
		AvgScrollPercent: stats.AvgScrollPercent,
		Pages:            stats.Pages,
		Referrers:        stats.Referrers,
		Countries:        stats.Countries,
		UTMSources:       stats.UTMSources,
	}, nil
}

type GetReadTimeseriesInput struct {
	Since       time.Time  `json:"since" jsonschema:"RFC3339 lower bound of the time range (inclusive)"`
	Until       *time.Time `json:"until,omitempty" jsonschema:"RFC3339 upper bound of the time range (exclusive); defaults to now"`
	Granularity string     `json:"granularity" jsonschema:"bucket size: minute (max 48h range), hour, or day"`
	Path        *string    `json:"path,omitempty" jsonschema:"optional exact path filter (e.g. /blog/my-post/)"`
}

type GetReadTimeseriesOutput struct {
	Since       time.Time          `json:"since"`
	Until       time.Time          `json:"until"`
	Granularity string             `json:"granularity"`
	Buckets     []state.ReadBucket `json:"buckets"`
}

func (h *handler) GetReadTimeseries(ctx context.Context, r *mcp.CallToolRequest, input GetReadTimeseriesInput) (
	*mcp.CallToolResult,
	GetReadTimeseriesOutput,
	error,
) {
	since, until, granularity, err := resolveTimeseriesRange(input.Since, input.Until, input.Granularity)
	if err != nil {
		return nil, GetReadTimeseriesOutput{}, err
	}

	queryCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	buckets, err := h.store.GetReadTimeseries(queryCtx, state.ReadTimeseriesFilter{
		Since:       since,
		Until:       until,
		Granularity: granularity,
		Path:        input.Path,
	})
	if err != nil {
		return nil, GetReadTimeseriesOutput{}, err
	}

	return nil, GetReadTimeseriesOutput{
		Since:       since,
		Until:       until,
		Granularity: string(granularity),
		Buckets:     buckets,
	}, nil
}

type ListReadsInput struct {
	Since            time.Time  `json:"since" jsonschema:"RFC3339 lower bound of the time range (inclusive)"`
	Until            *time.Time `json:"until,omitempty" jsonschema:"RFC3339 upper bound of the time range (exclusive); defaults to now"`
	Path             *string    `json:"path,omitempty" jsonschema:"optional exact path filter (e.g. /blog/my-post/)"`
	Referrer         *string    `json:"referrer,omitempty" jsonschema:"optional exact referrer hostname filter (empty string matches direct/missing referrer)"`
	Country          *string    `json:"country,omitempty" jsonschema:"optional 2-letter ISO country code filter (empty string matches missing country)"`
	UTMSource        *string    `json:"utm_source,omitempty" jsonschema:"optional exact utm_source filter (empty string matches missing utm_source)"`
	MinReadTimeMS    *int       `json:"min_read_time_ms,omitempty" jsonschema:"optional minimum read duration in milliseconds (inclusive)"`
	MinScrollPercent *int       `json:"min_scroll_percent,omitempty" jsonschema:"optional minimum scroll percentage (inclusive)"`
	Limit            *int       `json:"limit,omitempty" jsonschema:"maximum rows to return (default 50, max 200)"`
}

type ListReadsOutput struct {
	Since     time.Time          `json:"since"`
	Until     time.Time          `json:"until"`
	Reads     []state.ReadRecord `json:"reads"`
	Truncated bool               `json:"truncated"`
}

func (h *handler) ListReads(ctx context.Context, r *mcp.CallToolRequest, input ListReadsInput) (
	*mcp.CallToolResult,
	ListReadsOutput,
	error,
) {
	since, until, err := resolveTimeRange(input.Since, input.Until, maxTimeRange)
	if err != nil {
		return nil, ListReadsOutput{}, err
	}

	limit, err := resolveLimit(input.Limit, defaultListLimit, maxLimit)
	if err != nil {
		return nil, ListReadsOutput{}, err
	}

	if input.MinReadTimeMS != nil && *input.MinReadTimeMS < 0 {
		return nil, ListReadsOutput{}, fmt.Errorf("min_read_time_ms must be non-negative")
	}
	if input.MinScrollPercent != nil && *input.MinScrollPercent < 0 {
		return nil, ListReadsOutput{}, fmt.Errorf("min_scroll_percent must be non-negative")
	}

	queryCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	reads, err := h.store.ListReads(queryCtx, state.ListReadsFilter{
		Since:            since,
		Until:            until,
		Path:             input.Path,
		Referrer:         input.Referrer,
		Country:          input.Country,
		UTMSource:        input.UTMSource,
		MinReadTimeMS:    input.MinReadTimeMS,
		MinScrollPercent: input.MinScrollPercent,
		Limit:            limit + 1,
	})
	if err != nil {
		return nil, ListReadsOutput{}, err
	}

	reads, truncated := truncate(reads, limit)

	return nil, ListReadsOutput{
		Since:     since,
		Until:     until,
		Reads:     reads,
		Truncated: truncated,
	}, nil
}

type ListPostsInput struct {
	Status *string `json:"status,omitempty" jsonschema:"optional status filter: draft, published, or archived"`
	Limit  *int    `json:"limit,omitempty" jsonschema:"maximum posts to return (default 200, max 200)"`
}

type PostMetadataOutput struct {
	Slug        string           `json:"slug"`
	Title       string           `json:"title"`
	Description string           `json:"description,omitempty"`
	Status      state.PostStatus `json:"status"`
	Tags        []string         `json:"tags"`
	CreatedAt   time.Time        `json:"created_at"`
	PublishedAt *time.Time       `json:"published_at,omitempty"`
	UpdatedAt   *time.Time       `json:"updated_at,omitempty"`
}

type ListPostsOutput struct {
	Posts     []PostMetadataOutput `json:"posts"`
	Truncated bool                 `json:"truncated"`
}

func (h *handler) ListPosts(ctx context.Context, r *mcp.CallToolRequest, input ListPostsInput) (
	*mcp.CallToolResult,
	ListPostsOutput,
	error,
) {
	var status state.PostStatus
	if input.Status != nil && *input.Status != "" {
		status = state.PostStatus(*input.Status)
		if !status.Valid() {
			return nil, ListPostsOutput{}, fmt.Errorf("invalid status %q: must be draft, published, or archived", *input.Status)
		}
	}

	limit, err := resolveLimit(input.Limit, defaultListPostsLimit, maxLimit)
	if err != nil {
		return nil, ListPostsOutput{}, err
	}

	queryCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	posts, err := h.store.ListPostsWithTags(queryCtx, state.ListPostsOptions{
		Status: status,
		Limit:  limit + 1,
	})
	if err != nil {
		return nil, ListPostsOutput{}, err
	}

	posts, truncated := truncate(posts, limit)

	output := make([]PostMetadataOutput, len(posts))
	for i, post := range posts {
		item := PostMetadataOutput{
			Slug:        post.Slug,
			Title:       post.Title,
			Description: post.Description,
			Status:      post.Status,
			Tags:        post.Tags,
			CreatedAt:   post.CreatedAt.UTC(),
		}
		if !post.PublishedAt.IsZero() {
			t := post.PublishedAt.UTC()
			item.PublishedAt = &t
		}
		if !post.UpdatedAt.IsZero() {
			t := post.UpdatedAt.UTC()
			item.UpdatedAt = &t
		}
		output[i] = item
	}

	return nil, ListPostsOutput{
		Posts:     output,
		Truncated: truncated,
	}, nil
}
