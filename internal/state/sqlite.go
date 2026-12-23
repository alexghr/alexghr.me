package state

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	_ "github.com/mattn/go-sqlite3"
)

type Store struct {
	db *sql.DB
}

func Open(ctx context.Context, path string, maxConn int, readOnly bool) (*Store, error) {
	options := url.Values{
		"_foreign_keys": {"on"},
		"_busy_timeout": {"5000"},
	}
	if readOnly {
		options.Set("mode", "ro")
		options.Set("_query_only", "on")
	} else {
		options.Set("_journal_mode", "WAL")
		options.Set("_synchronous", "NORMAL")
	}

	var dsn string
	if path == ":memory:" {
		if readOnly {
			return nil, fmt.Errorf("cannot open in-memory database read-only")
		}
		dsn = (&url.URL{Scheme: "file", Opaque: ":memory:", RawQuery: options.Encode()}).String()
		maxConn = 1
	} else {
		if !readOnly {
			options.Set("mode", "rwc")
		}
		absPath, err := filepath.Abs(path)
		if err != nil {
			return nil, fmt.Errorf("resolve database path: %w", err)
		}
		if !readOnly {
			if err := os.MkdirAll(filepath.Dir(absPath), 0o700); err != nil {
				return nil, fmt.Errorf("create database directory: %w", err)
			}
		}

		dsn = (&url.URL{Scheme: "file", Path: absPath, RawQuery: options.Encode()}).String()
	}
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	db.SetMaxOpenConns(maxConn)

	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("connect database: %w", err)
	}

	return &Store{db: db}, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}
