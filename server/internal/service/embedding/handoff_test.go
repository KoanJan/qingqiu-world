package embedding_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"qingqiu-world-server/internal/config"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/embedding"
	"qingqiu-world-server/internal/service/kb"
	"qingqiu-world-server/internal/service/kb/paths"
)

type observedKBStorage struct {
	kb.EmbeddingStorage
	build func(int64)
	clean func(context.Context, int64, int64) error
}

func (s observedKBStorage) RequestHNSWBuild(configID int64) {
	if s.build != nil {
		s.build(configID)
	}
}

func (s observedKBStorage) Clean(ctx context.Context, kbID, configID int64) error {
	if s.clean != nil {
		return s.clean(ctx, kbID, configID)
	}
	return s.EmbeddingStorage.Clean(ctx, kbID, configID)
}

func TestKBSearchUsesCandidateFlatBeforeHNSWBuild(t *testing.T) {
	var calls atomic.Int64
	provider := recoveryProvider(t, &calls)
	db, root, a, b, book, chunks := prepareRecovery(t, provider.URL, 1)
	requireRecovery(t, db.Model(&book).Update("keyword_ratio", 0).Error)
	requireRecovery(t, kb.Start(context.Background(), 1))
	t.Cleanup(kb.Shutdown)

	graph := func(configID int64) string {
		return filepath.Join(config.Get().DataRoot, filepath.FromSlash(paths.Graph(book.ID, configID)))
	}
	holdB := make(chan struct{})
	handedOff := make(chan struct{})
	var release sync.Once
	storage := observedKBStorage{build: func(id int64) {
		if id == b.ID {
			close(handedOff)
			<-holdB
		}
		(kb.EmbeddingStorage{}).RequestHNSWBuild(id)
	}}
	ctx := startRecoveryCoordinator(t, storage)
	defer release.Do(func() { close(holdB) })
	waitGraph := func(id int64) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			var current model.KnowledgeBase
			requireRecovery(t, db.First(&current, book.ID).Error)
			if current.IndexType == model.KnowledgeBaseIndexTypeHNSW && current.IndexFilePath == paths.Graph(book.ID, id) {
				_, err := os.Stat(graph(id))
				requireRecovery(t, err)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("configuration %d did not build its HNSW graph", id)
	}
	query := func() {
		t.Helper()
		result, err := kb.SearchKB(ctx, book.ID, "recovery fixture", 1)
		requireRecovery(t, err)
		if len(result) != 1 || result[0].ChunkID != chunks[0].ID || result[0].Score < 0.99 {
			t.Fatalf("vector query returned wrong chunk or configuration: %+v", result)
		}
	}

	waitGraph(a.ID)
	query()
	task, err := embedding.Activate(ctx, b.ID)
	requireRecovery(t, err)
	select {
	case <-handedOff:
	case <-time.After(5 * time.Second):
		t.Fatal("candidate was never published")
	}
	status, err := embedding.GetStatus(ctx)
	requireRecovery(t, err)
	if status.ActiveConfigID != b.ID || status.TaskID != task.ID || status.Phase != model.EmbeddingCleaning {
		t.Fatalf("graph request arrived before publication: %+v", status)
	}
	// The graph handoff is deliberately held after the publication transaction.
	// Orthogonal A/B vectors make reuse of A's graph or vectors observable.
	query()
	var index model.KnowledgeBase
	requireRecovery(t, db.First(&index, book.ID).Error)
	if index.IndexType != model.KnowledgeBaseIndexTypeFlat || index.IndexFilePath != paths.Graph(book.ID, b.ID) {
		t.Fatalf("candidate did not use its Flat index: type=%v, path=%s", index.IndexType, index.IndexFilePath)
	}
	if _, err := os.Stat(graph(a.ID)); err != nil {
		t.Fatalf("fixture lost the retired graph before the Flat check: %v", err)
	}

	release.Do(func() { close(holdB) })
	waitRecoveryStatus(t, func(s embedding.Status) bool { return s.ActiveConfigID == b.ID && s.TaskID == 0 })
	waitGraph(b.ID)
	query()
	if _, err := os.Stat(graph(a.ID)); !os.IsNotExist(err) {
		t.Fatalf("retired graph is still present: %v", err)
	}

	// Reopen the graph under a new root using the same persisted KB row.
	kb.Shutdown()
	movedRoot := t.TempDir()
	requireRecovery(t, os.Rename(filepath.Join(root, "kb"), filepath.Join(movedRoot, "kb")))
	settings := config.Get()
	settings.DataRoot = movedRoot
	t.Cleanup(func() { settings.DataRoot = root })
	requireRecovery(t, kb.Start(context.Background(), 1))
	query()
	requireRecovery(t, db.First(&index, book.ID).Error)
	if index.IndexType != model.KnowledgeBaseIndexTypeHNSW || index.IndexFilePath != paths.Graph(book.ID, b.ID) {
		t.Fatalf("relocated KB did not retain its HNSW graph: %+v", index)
	}
}

func TestEmbeddingCleanupFailureKeepsNewConfigServingUntilRetry(t *testing.T) {
	var calls atomic.Int64
	provider := recoveryProvider(t, &calls)
	db, _, a, b, book, chunks := prepareRecovery(t, provider.URL, 1)
	var fail atomic.Bool
	fail.Store(true)
	store := observedKBStorage{clean: func(ctx context.Context, kbID, configID int64) error {
		if fail.Load() {
			return errors.New("fixture cleanup failure")
		}
		return (kb.EmbeddingStorage{}).Clean(ctx, kbID, configID)
	}}
	ctx := startRecoveryCoordinator(t, store)
	task, err := embedding.Activate(ctx, b.ID)
	requireRecovery(t, err)
	failed := waitRecoveryStatus(t, func(s embedding.Status) bool { return s.ErrorMessage == "fixture cleanup failure" })
	if failed.ActiveConfigID != b.ID || failed.TaskID != task.ID || failed.Phase != model.EmbeddingCleaning {
		t.Fatalf("cleanup failure changed the serving configuration or released the slot: %+v", failed)
	}
	third := model.EmbeddingConfig{BaseURL: provider.URL, ModelID: "third", EmbeddingDimension: 2, ProbeStatus: model.EmbeddingProbePassed}
	requireRecovery(t, db.Create(&third).Error)
	if _, err := embedding.Activate(ctx, third.ID); !errors.Is(err, embedding.ErrConflict) {
		t.Fatalf("accepted another switch before cleanup: %v", err)
	}
	query, err := embedding.EmbedSingle(ctx, "during cleanup failure", nil)
	requireRecovery(t, err)
	if len(query) != 2 || query[1] != 1 {
		t.Fatalf("cleanup failure changed query scope: %v", query)
	}
	fail.Store(false)
	requireRecovery(t, embedding.Retry(ctx, task.ID))
	waitRecoveryStatus(t, func(s embedding.Status) bool { return s.ActiveConfigID == b.ID && s.TaskID == 0 })
	for _, config := range []model.EmbeddingConfig{a, b} {
		match, err := store.Matches(ctx, book.ID, config.ID, chunks[0].ID, embedding.Fingerprint(chunks[0].SearchText), 2)
		requireRecovery(t, err)
		if match != (config.ID == b.ID) {
			t.Fatalf("incorrect KB vector after cleanup retry, config %d: %v", config.ID, match)
		}
	}
}

func startRecoveryCoordinator(t *testing.T, store embedding.KBStorage) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		embedding.Run(ctx, store, nil)
	}()
	t.Cleanup(func() { cancel(); <-done })
	return ctx
}

type cancelBarrierStore struct {
	interruptedStorage
	target  int64
	stored  chan struct{}
	release chan struct{}
}

func (s cancelBarrierStore) Store(ctx context.Context, kbID, configID, chunkID int64, fingerprint string, vector []float32) error {
	if err := s.EmbeddingStorage.Store(ctx, kbID, configID, chunkID, fingerprint, vector); err != nil {
		return err
	}
	if configID == s.target {
		select {
		case <-s.stored:
		default:
			close(s.stored)
		}
		select {
		case <-s.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func TestCancelledKBCandidateIsRebuiltOnReactivation(t *testing.T) {
	var calls atomic.Int64
	provider := recoveryProvider(t, &calls)
	_, _, a, b, book, chunks := prepareRecovery(t, provider.URL, 1)
	store := cancelBarrierStore{target: b.ID, stored: make(chan struct{}), release: make(chan struct{})}
	ctx := startRecoveryCoordinator(t, store)
	task, err := embedding.Activate(ctx, b.ID)
	requireRecovery(t, err)
	select {
	case <-store.stored:
	case <-time.After(5 * time.Second):
		t.Fatal("candidate never stored its first vector")
	}
	if embedding.ActiveConfigID() != a.ID {
		t.Fatal("candidate became active before its work was acknowledged")
	}
	requireRecovery(t, embedding.Cancel(ctx, task.ID))
	close(store.release)
	waitRecoveryStatus(t, func(s embedding.Status) bool { return s.ActiveConfigID == a.ID && s.TaskID == 0 })
	source := chunks[0]
	match, err := store.Matches(ctx, book.ID, b.ID, source.ID, embedding.Fingerprint(source.SearchText), 2)
	requireRecovery(t, err)
	if match {
		t.Fatal("cancellation retained the candidate KB vector")
	}
	next, err := embedding.Activate(ctx, b.ID)
	requireRecovery(t, err)
	if next.ID == task.ID {
		t.Fatal("reactivation reused the cancelled task")
	}
	waitRecoveryStatus(t, func(s embedding.Status) bool { return s.ActiveConfigID == b.ID && s.TaskID == 0 })
	match, err = store.Matches(ctx, book.ID, b.ID, source.ID, embedding.Fingerprint(source.SearchText), 2)
	requireRecovery(t, err)
	if !match || calls.Load() != 2 {
		t.Fatalf("reactivated candidate was not rebuilt: match=%v calls=%d", match, calls.Load())
	}
}

type failingCandidateStore struct {
	interruptedStorage
	blocked *atomic.Bool
}

func (s failingCandidateStore) Store(ctx context.Context, kbID, configID, chunkID int64, fingerprint string, vector []float32) error {
	if s.blocked.Load() {
		return errors.New("fixture candidate storage unavailable")
	}
	return s.EmbeddingStorage.Store(ctx, kbID, configID, chunkID, fingerprint, vector)
}

func TestFailedRebuildKeepsOldConfigServingAndRetriesSameTask(t *testing.T) {
	var calls atomic.Int64
	provider := recoveryProvider(t, &calls)
	_, _, a, b, _, _ := prepareRecovery(t, provider.URL, 1)
	var blocked atomic.Bool
	blocked.Store(true)
	ctx := startRecoveryCoordinator(t, failingCandidateStore{blocked: &blocked})
	task, err := embedding.Activate(ctx, b.ID)
	requireRecovery(t, err)
	failed := waitRecoveryStatus(t, func(s embedding.Status) bool { return s.Phase == model.EmbeddingFailed })
	if failed.ActiveConfigID != a.ID || failed.TargetConfigID != b.ID || failed.TaskID != task.ID ||
		failed.ErrorMessage != "fixture candidate storage unavailable" {
		t.Fatalf("failed build changed serving configuration or dropped diagnostic: %+v", failed)
	}
	blocked.Store(false)
	requireRecovery(t, embedding.Retry(ctx, task.ID))
	waitRecoveryStatus(t, func(s embedding.Status) bool { return s.ActiveConfigID == b.ID && s.TaskID == 0 })
	if calls.Load() != 2 {
		t.Fatalf("retry did not rerun the failed item: calls=%d", calls.Load())
	}
}
