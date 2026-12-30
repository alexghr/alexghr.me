package state

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

type ViewInit struct {
	RequestID string
	Path      string
	UserAgent *string
	Referrer  *string
	Country   *string
	UTMSource *string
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
	Pages      []ViewCount   `json:"pages"`
	Referrers  []ViewCount   `json:"referrers"`
	Countries  []ViewCount   `json:"countries"`
	UTMSources []ViewCount   `json:"utm_sources"`
	Errors     []ViewCount   `json:"errors"`
	Statuses   []StatusCount `json:"statuses"`
}

type ViewStatsFilter struct {
	Since  time.Time
	Until  time.Time
	Path   *string
	Status *int
	Limit  int
}

type ViewTimeseriesFilter struct {
	Since       time.Time
	Until       time.Time
	Granularity Granularity
	Path        *string
	Status      *int
}

type ViewBucket struct {
	Bucket time.Time `json:"bucket"`
	Count  int       `json:"count"`
}

type ListViewsFilter struct {
	Since     time.Time
	Until     time.Time
	Path      *string
	Referrer  *string
	Country   *string
	UTMSource *string
	Status    *int
	Limit     int
}

type ViewRecord struct {
	ID        int64     `json:"id"`
	RequestID string    `json:"request_id"`
	Path      string    `json:"path"`
	UserAgent string    `json:"user_agent,omitempty"`
	Referrer  string    `json:"referrer,omitempty"`
	Country   string    `json:"country,omitempty"`
	UTMSource string    `json:"utm_source,omitempty"`
	Status    int       `json:"status,omitempty"`
	CreatedAt time.Time `json:"created_at"`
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
		Pages:      []ViewCount{},
		Referrers:  []ViewCount{},
		Countries:  []ViewCount{},
		UTMSources: []ViewCount{},
		Errors:     []ViewCount{},
		Statuses:   []StatusCount{},
	}

	limit := filter.Limit
	if limit <= 0 {
		limit = 5
	}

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
		{"utm_source", 200, 300, false, &stats.UTMSources},
	}

	for _, group := range groups {
		w := newTimeRangeWhere(filter.Since, filter.Until)
		if filter.Status != nil {
			if group.errorsOnly {
				w.and("status >= ? AND status < ? AND status = ?", group.statusMin, group.statusMax, *filter.Status)
			} else {
				w.andIntEq("status", filter.Status)
			}
		} else {
			w.and("status >= ? AND status < ?", group.statusMin, group.statusMax)
		}
		w.andPath(filter.Path)

		query := `SELECT COALESCE(` + group.column + `, ''), COUNT(*)
			FROM views WHERE ` + w.clause() + `
			GROUP BY COALESCE(` + group.column + `, '') ORDER BY COUNT(*) DESC, 1 ASC LIMIT ?`

		items, err := queryRows(ctx, s.db, group.column+" stats", query, w.queryArgs(limit), func(rows *sql.Rows) (ViewCount, error) {
			var count ViewCount
			err := rows.Scan(&count.Value, &count.Count)
			return count, err
		})
		if err != nil {
			return ViewStats{}, err
		}
		*group.target = items
	}

	sw := newTimeRangeWhere(filter.Since, filter.Until).
		and("status IS NOT NULL").
		andPath(filter.Path).
		andIntEq("status", filter.Status)

	statusQuery := `SELECT status, COUNT(*) FROM views WHERE ` + sw.clause() + ` GROUP BY status ORDER BY COUNT(*) DESC, status ASC LIMIT ?`
	statuses, err := queryRows(ctx, s.db, "status stats", statusQuery, sw.queryArgs(limit), func(rows *sql.Rows) (StatusCount, error) {
		var count StatusCount
		err := rows.Scan(&count.Status, &count.Count)
		return count, err
	})
	if err != nil {
		return ViewStats{}, err
	}
	stats.Statuses = statuses

	return stats, nil
}

func (s *Store) GetViewTimeseries(ctx context.Context, filter ViewTimeseriesFilter) ([]ViewBucket, error) {
	format, err := filter.Granularity.sqliteFormat()
	if err != nil {
		return nil, err
	}

	w := newTimeRangeWhere(filter.Since, filter.Until).
		andPath(filter.Path).
		andIntEq("status", filter.Status)

	query := `SELECT strftime('` + format + `', created_at) AS bucket, COUNT(*)
		FROM views WHERE ` + w.clause() + `
		GROUP BY bucket ORDER BY bucket ASC`

	return queryRows(ctx, s.db, "view timeseries", query, w.queryArgs(), func(rows *sql.Rows) (ViewBucket, error) {
		var bucketStr string
		var count int
		if err := rows.Scan(&bucketStr, &count); err != nil {
			return ViewBucket{}, err
		}
		bucketTime, err := time.Parse(time.RFC3339, bucketStr)
		if err != nil {
			return ViewBucket{}, fmt.Errorf("parse bucket %q: %w", bucketStr, err)
		}
		return ViewBucket{Bucket: bucketTime, Count: count}, nil
	})
}

func (s *Store) GetUserAgents(ctx context.Context, filter ViewStatsFilter) ([]ViewCount, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 10
	}

	w := newTimeRangeWhere(filter.Since, filter.Until).
		andPath(filter.Path).
		andIntEq("status", filter.Status)

	query := `SELECT COALESCE(user_agent, ''), COUNT(*)
		FROM views WHERE ` + w.clause() + `
		GROUP BY COALESCE(user_agent, '') ORDER BY COUNT(*) DESC, 1 ASC LIMIT ?`

	return queryRows(ctx, s.db, "user agents", query, w.queryArgs(limit), func(rows *sql.Rows) (ViewCount, error) {
		var count ViewCount
		err := rows.Scan(&count.Value, &count.Count)
		return count, err
	})
}

func (s *Store) ListViews(ctx context.Context, filter ListViewsFilter) ([]ViewRecord, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}

	w := newTimeRangeWhere(filter.Since, filter.Until).
		andPath(filter.Path).
		andCoalescedEq("referrer", filter.Referrer).
		andCoalescedEq("country", filter.Country).
		andCoalescedEq("utm_source", filter.UTMSource).
		andIntEq("status", filter.Status)

	query := `SELECT id, request_id, path, COALESCE(user_agent, ''), COALESCE(referrer, ''), COALESCE(country, ''), COALESCE(utm_source, ''), COALESCE(status, 0), created_at
		FROM views WHERE ` + w.clause() + `
		ORDER BY created_at DESC, id DESC LIMIT ?`

	return queryRows(ctx, s.db, "views", query, w.queryArgs(limit), func(rows *sql.Rows) (ViewRecord, error) {
		var v ViewRecord
		var createdStr string
		if err := rows.Scan(&v.ID, &v.RequestID, &v.Path, &v.UserAgent, &v.Referrer, &v.Country, &v.UTMSource, &v.Status, &createdStr); err != nil {
			return ViewRecord{}, err
		}
		createdAt, err := time.Parse(time.RFC3339Nano, createdStr)
		if err != nil {
			return ViewRecord{}, fmt.Errorf("parse view created_at %q: %w", createdStr, err)
		}
		v.CreatedAt = createdAt
		return v, nil
	})
}

func (s *Store) InsertView(ctx context.Context, view ViewInit) (*View, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO views(request_id, path, user_agent, referrer, country, utm_source) VALUES(?, ?, ?, ?, ?, ?)`,
		view.RequestID, view.Path, view.UserAgent, view.Referrer, view.Country, view.UTMSource)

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
