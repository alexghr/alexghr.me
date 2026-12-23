package agent

import (
	"context"
	"net/http"
	"time"

	"github.com/alexghr/alexghr.me/internal/config"
	"github.com/alexghr/alexghr.me/internal/state"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type handler struct {
	store *state.Store
}

func NewMCPHandler(store *state.Store) (http.Handler, error) {
	h := &handler{
		store: store,
	}

	s := mcp.NewServer(&mcp.Implementation{Name: "alexghr.me", Version: config.Version}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "get_view_stats", Description: "get view stats"}, h.GetViewStats)

	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return s
	}, &mcp.StreamableHTTPOptions{JSONResponse: true}), nil
}

/*
get_view_stats(since, until, path?, status?, limit?) — top pages, referrers, countries, status-code totals, and 4xx/5xx errors.
get_view_timeseries(since, until, granularity, path?, status?) — minute, hour, or day buckets for traffic spikes and decay curves.
get_user_agents(since, until, path?, status?, limit?) — top User-Agents (to distinguish browsers vs. crawlers/AI agents).
list_views(since, until, path?, referrer?, country?, status?, limit?) — filtered raw rows (strictly capped) for inspecting bursts or spoofed referrers.
list_posts() — live slugs, titles, descriptions, status, tags, and published/updated dates.
*/

type GetViewStatsInput struct {
	Since time.Time  `json:"since" jsonschema:"the lower bound of the time range"`
	Until *time.Time `json:"until,omitempty" jsonschema:"the upper bound of the time range"`
}

type GetViewStatsOutput struct {
	Stats []state.ViewCount `json:"stats"`
}

func (h *handler) GetViewStats(ctx context.Context, r *mcp.CallToolRequest, input GetViewStatsInput) (
	*mcp.CallToolResult,
	GetViewStatsOutput,
	error,
) {
	until := time.Now()
	if input.Until != nil {
		until = *input.Until
	}
	stats, err := h.store.GetViewStats(ctx, input.Since, until)
	if err != nil {
		return nil, GetViewStatsOutput{}, err
	}

	output := GetViewStatsOutput{
		Stats: stats.Pages,
	}

	return nil, output, nil
}
