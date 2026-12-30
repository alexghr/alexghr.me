package state

import (
	"context"
	"fmt"
)

type ReadInit struct {
	ViewInit
	ReadTime      int
	ScrollPercent float32
}

type Read struct {
	ReadInit
	ID int64
}

func (s *Store) InsertRead(ctx context.Context, read ReadInit) (*Read, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO reads(request_id, path, query, fragment, user_agent, referrer, country, read_time_ms, scroll_percent) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		read.RequestID, read.Path, read.Query, read.Fragment, read.UserAgent, read.UserAgent, read.Referrer, read.Country, read.ReadTime, read.ScrollPercent)

	if err != nil {
		return nil, fmt.Errorf("insert read: %w", err)
	}

	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("get inserted read id: %w", err)
	}

	return &Read{ReadInit: read, ID: id}, nil
}
