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
