package state

import (
	"context"
	"path/filepath"
	"testing"
)

func ptr[T any](v T) *T { return &v }

func openTestStores(t *testing.T) (*Store, *Store) {
	t.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "test.sqlite3")

	rw, err := Open(ctx, dbPath, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rw.Close() })

	if err := rw.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	ro, err := Open(ctx, dbPath, 4, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ro.Close() })

	return rw, ro
}
