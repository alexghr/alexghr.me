package state

import (
	"context"
	"fmt"
	"time"
)

type ViewInit struct {
	RequestID string
	Path      string
	Query     string
	Fragment  string
	UserAgent *string
	Referrer  *string
	Country   *string
}

type View struct {
	ViewInit
	ID     int64
	Status int
}

type ViewCount struct {
	Value string `json:"value"`
	Count int    `json:"count"`
}

type StatusCount struct {
	Status int `json:"status"`
	Count  int `json:"count"`
}

type ViewStats struct {
	Pages     []ViewCount   `json:"pages"`
	Referrers []ViewCount   `json:"referrers"`
	Countries []ViewCount   `json:"countries"`
	Errors    []ViewCount   `json:"errors"`
	Statuses  []StatusCount `json:"statuses"`
}

type ViewStatsFilter struct {
	Since  time.Time
	Until  time.Time
	Path   *string
	Status *int
	Limit  int
}

type ViewGranularity string

const (
	ViewGranularityMinute ViewGranularity = "minute"
	ViewGranularityHour   ViewGranularity = "hour"
	ViewGranularityDay    ViewGranularity = "day"
)

func (g ViewGranularity) Valid() bool {
	switch g {
	case ViewGranularityMinute, ViewGranularityHour, ViewGranularityDay:
		return true
	default:
		return false
	}
}

type ViewTimeseriesFilter struct {
	Since       time.Time
	Until       time.Time
	Granularity ViewGranularity
	Path        *string
	Status      *int
}

type ViewBucket struct {
	Bucket time.Time `json:"bucket"`
	Count  int       `json:"count"`
}

type ListViewsFilter struct {
	Since    time.Time
	Until    time.Time
	Path     *string
	Referrer *string
	Country  *string
	Status   *int
	Limit    int
}

type ViewRecord struct {
	ID        int64     `json:"id"`
	RequestID string    `json:"request_id"`
	Path      string    `json:"path"`
	UserAgent string    `json:"user_agent,omitempty"`
	Referrer  string    `json:"referrer,omitempty"`
	Country   string    `json:"country,omitempty"`
	Status    int       `json:"status,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

func formatViewTimeBound(t time.Time) string {
	u := t.UTC()
	if u.Nanosecond() > 0 {
		u = u.Truncate(time.Second).Add(time.Second)
	}
	return u.Format(time.RFC3339)
}

func (s *Store) GetViewStats(ctx context.Context, since, until time.Time) (ViewStats, error) {
	return s.GetViewStatsFiltered(ctx, ViewStatsFilter{
		Since: since,
		Until: until,
		Limit: 5,
	})
}

func (s *Store) GetViewStatsFiltered(ctx context.Context, filter ViewStatsFilter) (ViewStats, error) {
	stats := ViewStats{
		Pages:     []ViewCount{},
		Referrers: []ViewCount{},
		Countries: []ViewCount{},
		Errors:    []ViewCount{},
		Statuses:  []StatusCount{},
	}

	limit := filter.Limit
	if limit <= 0 {
		limit = 5
	}

	sinceStr := formatViewTimeBound(filter.Since)
	untilStr := formatViewTimeBound(filter.Until)

	groups := []struct {
		column               string
		statusMin, statusMax int
		errorsOnly           bool
		target               *[]ViewCount
	}{
		{"path", 200, 300, false, &stats.Pages},
		{"path", 400, 600, true, &stats.Errors},
		{"referrer", 200, 300, false, &stats.Referrers},
		{"country", 200, 300, false, &stats.Countries},
	}

	for _, group := range groups {
		query := `SELECT COALESCE(` + group.column + `, ''), COUNT(*)
			FROM views WHERE created_at >= ? AND created_at < ?`
		args := []any{sinceStr, untilStr}

		if filter.Status != nil {
			if group.errorsOnly {
				query += ` AND status >= ? AND status < ? AND status = ?`
				args = append(args, group.statusMin, group.statusMax, *filter.Status)
			} else {
				query += ` AND status = ?`
				args = append(args, *filter.Status)
			}
		} else {
			query += ` AND status >= ? AND status < ?`
			args = append(args, group.statusMin, group.statusMax)
		}

		if filter.Path != nil && *filter.Path != "" {
			query += ` AND path = ?`
			args = append(args, *filter.Path)
		}

		query += ` GROUP BY COALESCE(` + group.column + `, '') ORDER BY COUNT(*) DESC, 1 ASC LIMIT ?`
		args = append(args, limit)

		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return ViewStats{}, fmt.Errorf("query %s stats: %w", group.column, err)
		}

		for rows.Next() {
			var count ViewCount
			if err := rows.Scan(&count.Value, &count.Count); err != nil {
				rows.Close()
				return ViewStats{}, fmt.Errorf("scan %s stats: %w", group.column, err)
			}
			*group.target = append(*group.target, count)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return ViewStats{}, fmt.Errorf("read %s stats: %w", group.column, err)
		}
	}

	statusQuery := `SELECT status, COUNT(*) FROM views WHERE created_at >= ? AND created_at < ? AND status IS NOT NULL`
	statusArgs := []any{sinceStr, untilStr}
	if filter.Path != nil && *filter.Path != "" {
		statusQuery += ` AND path = ?`
		statusArgs = append(statusArgs, *filter.Path)
	}
	if filter.Status != nil {
		statusQuery += ` AND status = ?`
		statusArgs = append(statusArgs, *filter.Status)
	}
	statusQuery += ` GROUP BY status ORDER BY COUNT(*) DESC, status ASC LIMIT ?`
	statusArgs = append(statusArgs, limit)

	rows, err := s.db.QueryContext(ctx, statusQuery, statusArgs...)
	if err != nil {
		return ViewStats{}, fmt.Errorf("query status stats: %w", err)
	}
	for rows.Next() {
		var count StatusCount
		if err := rows.Scan(&count.Status, &count.Count); err != nil {
			rows.Close()
			return ViewStats{}, fmt.Errorf("scan status stats: %w", err)
		}
		stats.Statuses = append(stats.Statuses, count)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return ViewStats{}, fmt.Errorf("read status stats: %w", err)
	}

	return stats, nil
}

func (s *Store) GetViewTimeseries(ctx context.Context, filter ViewTimeseriesFilter) ([]ViewBucket, error) {
	var format string
	switch filter.Granularity {
	case ViewGranularityMinute:
		format = "%Y-%m-%dT%H:%M:00Z"
	case ViewGranularityHour:
		format = "%Y-%m-%dT%H:00:00Z"
	case ViewGranularityDay:
		format = "%Y-%m-%dT00:00:00Z"
	default:
		return nil, fmt.Errorf("invalid granularity %q", filter.Granularity)
	}

	sinceStr := formatViewTimeBound(filter.Since)
	untilStr := formatViewTimeBound(filter.Until)

	query := `SELECT strftime('` + format + `', created_at) AS bucket, COUNT(*)
		FROM views WHERE created_at >= ? AND created_at < ?`
	args := []any{sinceStr, untilStr}

	if filter.Path != nil && *filter.Path != "" {
		query += ` AND path = ?`
		args = append(args, *filter.Path)
	}
	if filter.Status != nil {
		query += ` AND status = ?`
		args = append(args, *filter.Status)
	}
	query += ` GROUP BY bucket ORDER BY bucket ASC`

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query view timeseries: %w", err)
	}
	defer rows.Close()

	buckets := []ViewBucket{}
	for rows.Next() {
		var bucketStr string
		var count int
		if err := rows.Scan(&bucketStr, &count); err != nil {
			return nil, fmt.Errorf("scan view timeseries: %w", err)
		}
		bucketTime, err := time.Parse(time.RFC3339, bucketStr)
		if err != nil {
			return nil, fmt.Errorf("parse bucket %q: %w", bucketStr, err)
		}
		buckets = append(buckets, ViewBucket{
			Bucket: bucketTime,
			Count:  count,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read view timeseries: %w", err)
	}

	return buckets, nil
}

func (s *Store) GetUserAgents(ctx context.Context, filter ViewStatsFilter) ([]ViewCount, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 10
	}

	sinceStr := formatViewTimeBound(filter.Since)
	untilStr := formatViewTimeBound(filter.Until)

	query := `SELECT COALESCE(user_agent, ''), COUNT(*)
		FROM views WHERE created_at >= ? AND created_at < ?`
	args := []any{sinceStr, untilStr}

	if filter.Path != nil && *filter.Path != "" {
		query += ` AND path = ?`
		args = append(args, *filter.Path)
	}
	if filter.Status != nil {
		query += ` AND status = ?`
		args = append(args, *filter.Status)
	}
	query += ` GROUP BY COALESCE(user_agent, '') ORDER BY COUNT(*) DESC, 1 ASC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query user agents: %w", err)
	}
	defer rows.Close()

	agents := []ViewCount{}
	for rows.Next() {
		var count ViewCount
		if err := rows.Scan(&count.Value, &count.Count); err != nil {
			return nil, fmt.Errorf("scan user agents: %w", err)
		}
		agents = append(agents, count)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read user agents: %w", err)
	}

	return agents, nil
}

func (s *Store) ListViews(ctx context.Context, filter ListViewsFilter) ([]ViewRecord, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}

	sinceStr := formatViewTimeBound(filter.Since)
	untilStr := formatViewTimeBound(filter.Until)

	query := `SELECT id, request_id, path, COALESCE(user_agent, ''), COALESCE(referrer, ''), COALESCE(country, ''), COALESCE(status, 0), created_at
		FROM views WHERE created_at >= ? AND created_at < ?`
	args := []any{sinceStr, untilStr}

	if filter.Path != nil && *filter.Path != "" {
		query += ` AND path = ?`
		args = append(args, *filter.Path)
	}
	if filter.Referrer != nil {
		query += ` AND COALESCE(referrer, '') = ?`
		args = append(args, *filter.Referrer)
	}
	if filter.Country != nil {
		query += ` AND COALESCE(country, '') = ?`
		args = append(args, *filter.Country)
	}
	if filter.Status != nil {
		query += ` AND status = ?`
		args = append(args, *filter.Status)
	}
	query += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query views: %w", err)
	}
	defer rows.Close()

	views := []ViewRecord{}
	for rows.Next() {
		var v ViewRecord
		var createdStr string
		if err := rows.Scan(&v.ID, &v.RequestID, &v.Path, &v.UserAgent, &v.Referrer, &v.Country, &v.Status, &createdStr); err != nil {
			return nil, fmt.Errorf("scan view: %w", err)
		}
		createdAt, err := time.Parse(time.RFC3339Nano, createdStr)
		if err != nil {
			return nil, fmt.Errorf("parse view created_at %q: %w", createdStr, err)
		}
		v.CreatedAt = createdAt
		views = append(views, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read views: %w", err)
	}

	return views, nil
}

func (s *Store) InsertView(ctx context.Context, view ViewInit) (*View, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO views(request_id, path, user_agent, referrer, country) VALUES(?, ?, ?, ?, ?)`,
		view.RequestID, view.Path, view.UserAgent, view.Referrer, view.Country)

	if err != nil {
		return nil, fmt.Errorf("insert view: %w", err)
	}

	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("get inserted view id: %w", err)
	}

	return &View{ViewInit: view, ID: id}, nil
}

func (s *Store) SetStatusCode(ctx context.Context, id int64, status int) error {
	res, err := s.db.ExecContext(ctx, `UPDATE views SET status = ? WHERE id = ? AND status IS NULL`, status, id)
	if err != nil {
		return fmt.Errorf("update view status: %w", err)
	}

	count, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("count rows: %w", err)
	}

	if count != 1 {
		return fmt.Errorf("did not update 1 row id=%d status=%d", id, status)
	}

	return nil
}
