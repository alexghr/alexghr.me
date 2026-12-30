package state

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

type Granularity string

const (
	GranularityMinute Granularity = "minute"
	GranularityHour   Granularity = "hour"
	GranularityDay    Granularity = "day"
)

func (g Granularity) Valid() bool {
	switch g {
	case GranularityMinute, GranularityHour, GranularityDay:
		return true
	default:
		return false
	}
}

func (g Granularity) sqliteFormat() (string, error) {
	switch g {
	case GranularityMinute:
		return "%Y-%m-%dT%H:%M:00Z", nil
	case GranularityHour:
		return "%Y-%m-%dT%H:00:00Z", nil
	case GranularityDay:
		return "%Y-%m-%dT00:00:00Z", nil
	default:
		return "", fmt.Errorf("invalid granularity %q", g)
	}
}

func formatTimeBound(t time.Time) string {
	u := t.UTC()
	if u.Nanosecond() > 0 {
		u = u.Truncate(time.Second).Add(time.Second)
	}
	return u.Format(time.RFC3339)
}

type whereBuilder struct {
	clauses []string
	args    []any
}

func newTimeRangeWhere(since, until time.Time) *whereBuilder {
	return &whereBuilder{
		clauses: []string{"created_at >= ?", "created_at < ?"},
		args:    []any{formatTimeBound(since), formatTimeBound(until)},
	}
}

func (w *whereBuilder) and(expr string, args ...any) *whereBuilder {
	w.clauses = append(w.clauses, expr)
	w.args = append(w.args, args...)
	return w
}

func (w *whereBuilder) andPath(path *string) *whereBuilder {
	if path != nil && *path != "" {
		w.and("path = ?", *path)
	}
	return w
}

func (w *whereBuilder) andCoalescedEq(column string, value *string) *whereBuilder {
	if value != nil {
		w.and("COALESCE("+column+", '') = ?", *value)
	}
	return w
}

func (w *whereBuilder) andIntEq(column string, value *int) *whereBuilder {
	if value != nil {
		w.and(column+" = ?", *value)
	}
	return w
}

func (w *whereBuilder) andMinInt(column string, value *int) *whereBuilder {
	if value != nil {
		w.and(column+" >= ?", *value)
	}
	return w
}

func (w *whereBuilder) clause() string {
	return strings.Join(w.clauses, " AND ")
}

func (w *whereBuilder) queryArgs(extra ...any) []any {
	out := make([]any, 0, len(w.args)+len(extra))
	out = append(out, w.args...)
	out = append(out, extra...)
	return out
}

func queryRows[T any](
	ctx context.Context,
	db *sql.DB,
	label string,
	query string,
	args []any,
	scan func(*sql.Rows) (T, error),
) ([]T, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query %s: %w", label, err)
	}
	defer rows.Close()

	items := []T{}
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, fmt.Errorf("scan %s: %w", label, err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", label, err)
	}

	return items, nil
}
