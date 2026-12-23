package state

import (
	"context"
	"fmt"
	"time"
)

type ViewInit struct {
	RequestID string
	Path      string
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

func (s *Store) GetViewStats(ctx context.Context, since, until time.Time) (ViewStats, error) {
	return s.GetViewStatsFiltered(ctx, ViewStatsFilter{
		Since: since,
		Until: until,
		Limit: 5,
	})
}

func (s *Store) GetViewStatsFiltered(ctx context.Context, filter ViewStatsFilter) (ViewStats, error) {
	var stats ViewStats

	limit := filter.Limit
	if limit <= 0 {
		limit = 5
	}

	sinceStr := filter.Since.UTC().Format(time.RFC3339)
	untilStr := filter.Until.UTC().Format(time.RFC3339)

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
