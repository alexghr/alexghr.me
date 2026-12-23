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
	defaultStatsLimit = 10
	maxStatsLimit     = 200
	maxTimeRange      = 90 * 24 * time.Hour
	queryTimeout      = 5 * time.Second
)

type handler struct {
	store *state.Store
}

func NewMCPHandler(store *state.Store, token string) (http.Handler, error) {
	if token == "" {
		return nil, fmt.Errorf("missing MCP bearer token")
	}

	h := &handler{
		store: store,
	}

	s := mcp.NewServer(&mcp.Implementation{Name: "alexghr.me", Version: config.Version}, nil)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_view_stats",
		Description: "Get aggregated view statistics (top pages, referrers, countries, HTTP status totals, and 4xx/5xx errors) for a time range, optionally filtered by path or status code.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, h.GetViewStats)

	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return s
	}, &mcp.StreamableHTTPOptions{
		JSONResponse: true,
		Stateless:    true,
	})

	return bearerAuth(token, mcpHandler), nil
}

func bearerAuth(token string, next http.Handler) http.Handler {
	expected := []byte(token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(got), expected) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

/*
get_view_stats(since, until, path?, status?, limit?) — top pages, referrers, countries, status-code totals, and 4xx/5xx errors.
get_view_timeseries(since, until, granularity, path?, status?) — minute, hour, or day buckets for traffic spikes and decay curves.
get_user_agents(since, until, path?, status?, limit?) — top User-Agents (to distinguish browsers vs. crawlers/AI agents).
list_views(since, until, path?, referrer?, country?, status?, limit?) — filtered raw rows (strictly capped) for inspecting bursts or spoofed referrers.
list_posts() — live slugs, titles, descriptions, status, tags, and published/updated dates.
*/

type GetViewStatsInput struct {
	Since  time.Time  `json:"since" jsonschema:"RFC3339 lower bound of the time range (inclusive)"`
	Until  *time.Time `json:"until,omitempty" jsonschema:"RFC3339 upper bound of the time range (exclusive); defaults to now"`
	Path   *string    `json:"path,omitempty" jsonschema:"optional exact path filter (e.g. /posts/my-post)"`
	Status *int       `json:"status,omitempty" jsonschema:"optional HTTP status code filter (e.g. 200, 404)"`
	Limit  *int       `json:"limit,omitempty" jsonschema:"maximum rows per category (default 10, max 200)"`
}

type GetViewStatsOutput struct {
	Since     time.Time           `json:"since"`
	Until     time.Time           `json:"until"`
	Pages     []state.ViewCount   `json:"pages"`
	Referrers []state.ViewCount   `json:"referrers"`
	Countries []state.ViewCount   `json:"countries"`
	Errors    []state.ViewCount   `json:"errors"`
	Statuses  []state.StatusCount `json:"statuses"`
}

func (h *handler) GetViewStats(ctx context.Context, r *mcp.CallToolRequest, input GetViewStatsInput) (
	*mcp.CallToolResult,
	GetViewStatsOutput,
	error,
) {
	if input.Since.IsZero() {
		return nil, GetViewStatsOutput{}, fmt.Errorf("since is required")
	}

	since := input.Since.UTC()
	until := time.Now().UTC()
	if input.Until != nil {
		until = input.Until.UTC()
	}

	if !until.After(since) {
		return nil, GetViewStatsOutput{}, fmt.Errorf("until must be after since")
	}
	if until.Sub(since) > maxTimeRange {
		return nil, GetViewStatsOutput{}, fmt.Errorf("time range exceeds maximum of %d days", int(maxTimeRange/(24*time.Hour)))
	}

	limit := defaultStatsLimit
	if input.Limit != nil {
		if *input.Limit <= 0 {
			return nil, GetViewStatsOutput{}, fmt.Errorf("limit must be positive")
		}
		limit = min(*input.Limit, maxStatsLimit)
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
		Since:     since,
		Until:     until,
		Pages:     stats.Pages,
		Referrers: stats.Referrers,
		Countries: stats.Countries,
		Errors:    stats.Errors,
		Statuses:  stats.Statuses,
	}, nil
}
