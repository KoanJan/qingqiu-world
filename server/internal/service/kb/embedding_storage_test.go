package kb

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"qingqiu-world-server/internal/config"
)

func TestEmbeddingStorageSeparatesConfigurations(t *testing.T) {
	t.Setenv("DATA_ROOT", t.TempDir())
	config.Init()
	const kbID = 17
	path := vectorPath(kbID)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	store, err := newVectorStore(path)
	if err != nil {
		t.Fatal(err)
	}
	store.Close()

	ctx := context.Background()
	storage := EmbeddingStorage{}
	if err = storage.Store(ctx, kbID, 1, 9, "a", []float32{1, 0}); err != nil {
		t.Fatal(err)
	}
	if err = storage.Store(ctx, kbID, 2, 9, "b", []float32{0, 1}); err != nil {
		t.Fatal(err)
	}
	for id, fingerprint := range map[int64]string{1: "a", 2: "b"} {
		if match, err := storage.Matches(ctx, kbID, id, 9, fingerprint, 2); err != nil || !match {
			t.Fatalf("configuration %d does not contain its own vector: %v", id, err)
		}
	}
	if err = storage.Clean(ctx, kbID, 1); err != nil {
		t.Fatal(err)
	}
	if match, err := storage.Matches(ctx, kbID, 1, 9, "a", 2); err != nil || match {
		t.Fatalf("old vector was not cleaned: %v", err)
	}
	if match, err := storage.Matches(ctx, kbID, 2, 9, "b", 2); err != nil || !match {
		t.Fatalf("cleanup removed active vector: %v", err)
	}
	if err = storage.Store(ctx, kbID+1, 2, 9, "b", []float32{0, 1}); err == nil {
		t.Fatal("missing store was silently created")
	}
}
