package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestReclaimSQLiteFreelistSkipsSmallFreelist(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	reclaimed, freelist, err := store.ReclaimSQLiteFreelist(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if reclaimed {
		t.Fatalf("unexpected vacuum on freelist=%d", freelist)
	}
}
