package state

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"
)

const ReadCompletionScrollPercent = 75

type ReadInit struct {
	ViewInit
	ReadTime      int
	ScrollPercent int
}

type Read struct {
	ReadInit
	ID int64
}

type ReadPageStats struct {
	Path             string  `json:"path"`
	Count            int     `json:"count"`
	MedianReadTimeMS int     `json:"median_read_time_ms"`
	CompletionRate   float64 `json:"completion_rate"`
}

type ReadStats struct {
	TotalReads       int             `json:"total_reads"`
	MedianReadTimeMS int             `json:"median_read_time_ms"`
	CompletionRate   float64         `json:"completion_rate"`
	Pages            []ReadPageStats `json:"pages"`
}

type ReadGroupStats struct {
	Value            string  `json:"value"`
	Count            int     `json:"count"`
	AvgReadTimeMS    float64 `json:"avg_read_time_ms"`
	AvgScrollPercent float64 `json:"avg_scroll_percent"`
}

type ReadStatsFiltered struct {
	TotalReads       int              `json:"total_reads"`
	AvgReadTimeMS    float64          `json:"avg_read_time_ms"`
	MinReadTimeMS    int              `json:"min_read_time_ms"`
	MaxReadTimeMS    int              `json:"max_read_time_ms"`
	AvgScrollPercent float64          `json:"avg_scroll_percent"`
	Pages            []ReadGroupStats `json:"pages"`
	Referrers        []ReadGroupStats `json:"referrers"`
	Countries        []ReadGroupStats `json:"countries"`
}

type ReadStatsFilter struct {
	Since time.Time
	Until time.Time
	Path  *string
	Limit int
}

type ReadTimeseriesFilter struct {
	Since       time.Time
	Until       time.Time
	Granularity ViewGranularity
	Path        *string
}

type ReadBucket struct {
	Bucket           time.Time `json:"bucket"`
	Count            int       `json:"count"`
	AvgReadTimeMS    float64   `json:"avg_read_time_ms"`
	AvgScrollPercent float64   `json:"avg_scroll_percent"`
}

type ListReadsFilter struct {
	Since            time.Time
	Until            time.Time
	Path             *string
	Referrer         *string
	Country          *string
	MinReadTimeMS    *int
	MinScrollPercent *float64
	Limit            int
}

type ReadRecord struct {
	ID            int64     `json:"id"`
	RequestID     string    `json:"request_id"`
	Path          string    `json:"path"`
	UserAgent     string    `json:"user_agent,omitempty"`
	Referrer      string    `json:"referrer,omitempty"`
	Country       string    `json:"country,omitempty"`
	ReadTimeMS    int       `json:"read_time_ms"`
	ScrollPercent float64   `json:"scroll_percent"`
	CreatedAt     time.Time `json:"created_at"`
}

func (s *Store) GetReadStatsFiltered(ctx context.Context, filter ReadStatsFilter) (ReadStatsFiltered, error) {
	stats := ReadStatsFiltered{
		Pages:     []ReadGroupStats{},
		Referrers: []ReadGroupStats{},
		Countries: []ReadGroupStats{},
	}

	limit := filter.Limit
	if limit <= 0 {
		limit = 10
	}

	sinceStr := formatViewTimeBound(filter.Since)
	untilStr := formatViewTimeBound(filter.Until)

	summaryQuery := `SELECT COUNT(*),
			COALESCE(AVG(read_time_ms), 0),
			CAST(COALESCE(MIN(read_time_ms), 0) AS INTEGER),
			CAST(COALESCE(MAX(read_time_ms), 0) AS INTEGER),
			COALESCE(AVG(scroll_percent), 0)
		FROM reads WHERE created_at >= ? AND created_at < ?`
	summaryArgs := []any{sinceStr, untilStr}
	if filter.Path != nil && *filter.Path != "" {
		summaryQuery += ` AND path = ?`
		summaryArgs = append(summaryArgs, *filter.Path)
	}

	if err := s.db.QueryRowContext(ctx, summaryQuery, summaryArgs...).Scan(
		&stats.TotalReads,
		&stats.AvgReadTimeMS,
		&stats.MinReadTimeMS,
		&stats.MaxReadTimeMS,
		&stats.AvgScrollPercent,
	); err != nil {
		return ReadStatsFiltered{}, fmt.Errorf("query read summary stats: %w", err)
	}

	groups := []struct {
		column string
		target *[]ReadGroupStats
	}{
		{"path", &stats.Pages},
		{"referrer", &stats.Referrers},
		{"country", &stats.Countries},
	}

	for _, group := range groups {
		query := `SELECT COALESCE(` + group.column + `, ''), COUNT(*), COALESCE(AVG(read_time_ms), 0), COALESCE(AVG(scroll_percent), 0)
			FROM reads WHERE created_at >= ? AND created_at < ?`
		args := []any{sinceStr, untilStr}

		if filter.Path != nil && *filter.Path != "" {
			query += ` AND path = ?`
			args = append(args, *filter.Path)
		}

		query += ` GROUP BY COALESCE(` + group.column + `, '') ORDER BY COUNT(*) DESC, 1 ASC LIMIT ?`
		args = append(args, limit)

		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return ReadStatsFiltered{}, fmt.Errorf("query read %s stats: %w", group.column, err)
		}

		for rows.Next() {
			var item ReadGroupStats
			if err := rows.Scan(&item.Value, &item.Count, &item.AvgReadTimeMS, &item.AvgScrollPercent); err != nil {
				rows.Close()
				return ReadStatsFiltered{}, fmt.Errorf("scan read %s stats: %w", group.column, err)
			}
			*group.target = append(*group.target, item)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return ReadStatsFiltered{}, fmt.Errorf("read %s stats: %w", group.column, err)
		}
	}

	return stats, nil
}

func (s *Store) GetReadTimeseries(ctx context.Context, filter ReadTimeseriesFilter) ([]ReadBucket, error) {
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

	query := `SELECT strftime('` + format + `', created_at) AS bucket, COUNT(*), COALESCE(AVG(read_time_ms), 0), COALESCE(AVG(scroll_percent), 0)
		FROM reads WHERE created_at >= ? AND created_at < ?`
	args := []any{sinceStr, untilStr}

	if filter.Path != nil && *filter.Path != "" {
		query += ` AND path = ?`
		args = append(args, *filter.Path)
	}
	query += ` GROUP BY bucket ORDER BY bucket ASC`

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query read timeseries: %w", err)
	}
	defer rows.Close()

	buckets := []ReadBucket{}
	for rows.Next() {
		var bucketStr string
		var b ReadBucket
		if err := rows.Scan(&bucketStr, &b.Count, &b.AvgReadTimeMS, &b.AvgScrollPercent); err != nil {
			return nil, fmt.Errorf("scan read timeseries: %w", err)
		}
		bucketTime, err := time.Parse(time.RFC3339, bucketStr)
		if err != nil {
			return nil, fmt.Errorf("parse bucket %q: %w", bucketStr, err)
		}
		b.Bucket = bucketTime
		buckets = append(buckets, b)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read read timeseries: %w", err)
	}

	return buckets, nil
}

func (s *Store) ListReads(ctx context.Context, filter ListReadsFilter) ([]ReadRecord, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}

	sinceStr := formatViewTimeBound(filter.Since)
	untilStr := formatViewTimeBound(filter.Until)

	query := `SELECT id, request_id, path, COALESCE(user_agent, ''), COALESCE(referrer, ''), COALESCE(country, ''), CAST(read_time_ms AS INTEGER), scroll_percent, created_at
		FROM reads WHERE created_at >= ? AND created_at < ?`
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
	if filter.MinReadTimeMS != nil {
		query += ` AND read_time_ms >= ?`
		args = append(args, *filter.MinReadTimeMS)
	}
	if filter.MinScrollPercent != nil {
		query += ` AND scroll_percent >= ?`
		args = append(args, *filter.MinScrollPercent)
	}
	query += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query reads: %w", err)
	}
	defer rows.Close()

	reads := []ReadRecord{}
	for rows.Next() {
		var r ReadRecord
		var createdStr string
		if err := rows.Scan(&r.ID, &r.RequestID, &r.Path, &r.UserAgent, &r.Referrer, &r.Country, &r.ReadTimeMS, &r.ScrollPercent, &createdStr); err != nil {
			return nil, fmt.Errorf("scan read: %w", err)
		}
		createdAt, err := time.Parse(time.RFC3339Nano, createdStr)
		if err != nil {
			return nil, fmt.Errorf("parse read created_at %q: %w", createdStr, err)
		}
		r.CreatedAt = createdAt
		reads = append(reads, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read reads: %w", err)
	}

	return reads, nil
}

func (s *Store) InsertRead(ctx context.Context, read ReadInit) (*Read, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO reads(request_id, path, user_agent, referrer, country, read_time_ms, scroll_percent) VALUES(?, ?, ?, ?, ?, ?, ?)`,
		read.RequestID, read.Path, read.UserAgent, read.Referrer, read.Country, read.ReadTime, read.ScrollPercent)

	if err != nil {
		return nil, fmt.Errorf("insert read: %w", err)
	}

	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("get inserted read id: %w", err)
	}

	return &Read{ReadInit: read, ID: id}, nil
}

func (s *Store) GetReadStats(ctx context.Context, since, until time.Time) (ReadStats, error) {
	const pageLimit = 5

	sinceStr := formatViewTimeBound(since)
	untilStr := formatViewTimeBound(until)

	rows, err := s.db.QueryContext(ctx, `SELECT path, read_time_ms, scroll_percent
		FROM reads
		WHERE created_at >= ? AND created_at < ?
		ORDER BY read_time_ms ASC`, sinceStr, untilStr)
	if err != nil {
		return ReadStats{}, fmt.Errorf("query read stats: %w", err)
	}
	defer rows.Close()

	type pageAccumulator struct {
		times     []int
		completed int
	}

	var allTimes []int
	var totalCompleted int
	byPath := make(map[string]*pageAccumulator)

	for rows.Next() {
		var path string
		var readTimeMS int
		var scrollPercent int
		if err := rows.Scan(&path, &readTimeMS, &scrollPercent); err != nil {
			return ReadStats{}, fmt.Errorf("scan read stats: %w", err)
		}

		allTimes = append(allTimes, readTimeMS)
		completed := scrollPercent >= ReadCompletionScrollPercent
		if completed {
			totalCompleted++
		}

		acc, ok := byPath[path]
		if !ok {
			acc = &pageAccumulator{}
			byPath[path] = acc
		}
		acc.times = append(acc.times, readTimeMS)
		if completed {
			acc.completed++
		}
	}
	if err := rows.Err(); err != nil {
		return ReadStats{}, fmt.Errorf("read stats rows: %w", err)
	}

	stats := ReadStats{
		TotalReads:       len(allTimes),
		MedianReadTimeMS: medianInt(allTimes),
		Pages:            make([]ReadPageStats, 0, len(byPath)),
	}
	if stats.TotalReads > 0 {
		stats.CompletionRate = float64(totalCompleted) / float64(stats.TotalReads)
	}

	for path, acc := range byPath {
		stats.Pages = append(stats.Pages, ReadPageStats{
			Path:             path,
			Count:            len(acc.times),
			MedianReadTimeMS: medianInt(acc.times),
			CompletionRate:   float64(acc.completed) / float64(len(acc.times)),
		})
	}

	slices.SortFunc(stats.Pages, func(a, b ReadPageStats) int {
		if c := cmp.Compare(b.Count, a.Count); c != 0 {
			return c
		}
		return cmp.Compare(a.Path, b.Path)
	})
	if len(stats.Pages) > pageLimit {
		stats.Pages = stats.Pages[:pageLimit]
	}

	return stats, nil
}

func medianInt(sorted []int) int {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	mid := n / 2
	if n%2 == 1 {
		return sorted[mid]
	}
	return (sorted[mid-1] + sorted[mid]) / 2
}
