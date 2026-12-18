package embedding_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"qingqiu-world-server/internal/config"
	"qingqiu-world-server/internal/database"
	"qingqiu-world-server/internal/migration/dev/unreleased/scripts"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/embedding"
	"qingqiu-world-server/internal/service/kb"

	"gorm.io/gorm"
)

const (
	recoveryScenario = "QINGQIU_EMBEDDING_RECOVERY_SCENARIO"
	recoveryTarget   = "QINGQIU_EMBEDDING_RECOVERY_TARGET"
	interruptedExit  = 87
)

// The child exits inside the real coordinator call. Each hook coincides with
// a SQLite transaction boundary or a call between the two vector databases.
type interruptedStorage struct {
	kb.EmbeddingStorage
	point  string
	target int64
}

func (s interruptedStorage) Matches(ctx context.Context, kbID, configID, chunkID int64, fingerprint string, dimension int) (bool, error) {
	if s.point == "scan-page" || s.point == "claimed-item" {
		os.Exit(interruptedExit)
	}
	return s.EmbeddingStorage.Matches(ctx, kbID, configID, chunkID, fingerprint, dimension)
}

func (s interruptedStorage) Store(ctx context.Context, kbID, configID, chunkID int64, fingerprint string, vector []float32) error {
	err := s.EmbeddingStorage.Store(ctx, kbID, configID, chunkID, fingerprint, vector)
	if err == nil && s.point == "kb-committed" {
		os.Exit(interruptedExit)
	}
	return err
}

func (s interruptedStorage) RequestHNSWBuild(id int64) {
	if s.point == "published" && id == s.target {
		os.Exit(interruptedExit)
	}
}

func TestEmbeddingRecoveryChild(t *testing.T) {
	point := os.Getenv(recoveryScenario)
	if point == "" {
		t.Skip("subprocess fixture")
	}
	config.Init()
	db := openRecoveryDB(t)
	target, err := strconv.ParseInt(os.Getenv(recoveryTarget), 10, 64)
	requireRecovery(t, err)
	if point == "before-publication" {
		requireRecovery(t, db.Callback().Update().Before("gorm:update").Register("test:interrupt-publication", func(tx *gorm.DB) {
			values, ok := tx.Statement.Dest.(map[string]interface{})
			if ok && tx.Statement.Table == "embedding_settings" && values["active_config_id"] == target {
				os.Exit(interruptedExit)
			}
		}))
	}
	requireRecovery(t, embedding.Restore())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if point == "resume" {
		done := make(chan struct{})
		go func() {
			defer close(done)
			embedding.Run(ctx, interruptedStorage{}, nil)
		}()
		defer func() { cancel(); <-done }()
		waitRecoveryStatus(t, func(status embedding.Status) bool {
			if status.Phase == model.EmbeddingFailed || status.ErrorStatus != 0 || status.ErrorMessage != "" {
				t.Fatalf("switch recovery failed: %+v", status)
			}
			if status.TaskID == 0 && status.ActiveConfigID != target {
				t.Fatalf("switch ended without publishing candidate %d: %+v", target, status)
			}
			return status.TaskID == 0
		})
		if embedding.ActiveConfigID() != target {
			t.Fatal("runtime did not restore the published candidate")
		}
		return
	}
	embedding.Run(ctx, interruptedStorage{point: point, target: target}, nil)
	t.Fatalf("did not reach interruption point %q", point)
}

func TestEmbeddingSwitchRecoversAcrossProcessExit(t *testing.T) {
	for _, test := range []struct {
		point     string
		chunks    int
		cursor    int64
		state     model.EmbeddingItemState
		preCalls  int64
		published bool
	}{
		{"scan-page", 129, 128, model.EmbeddingRunning, 0, false},
		{"claimed-item", 1, 1, model.EmbeddingRunning, 0, false},
		{"kb-committed", 1, 1, model.EmbeddingRunning, 1, false},
		{"before-publication", 1, 1, model.EmbeddingItemDone, 1, false},
		{"published", 1, 1, model.EmbeddingItemDone, 1, true},
	} {
		t.Run(test.point, func(t *testing.T) {
			var calls atomic.Int64
			provider := recoveryProvider(t, &calls)
			db, root, a, b, book, chunks := prepareRecovery(t, provider.URL, test.chunks)
			task, err := embedding.Activate(context.Background(), b.ID)
			requireRecovery(t, err)
			runRecoveryChild(t, root, b.ID, test.point)

			var step model.EmbeddingRebuildScan
			var first model.EmbeddingRebuildItem
			requireRecovery(t, db.Where("task_id=? AND source_kind=?", task.ID, model.EmbeddingKBChunk).Take(&step).Error)
			requireRecovery(t, db.Where("task_id=? AND source_kind=? AND source_id=?", task.ID, model.EmbeddingKBChunk, chunks[0].ID).Take(&first).Error)
			if step.CursorID != test.cursor || step.UpperID != int64(test.chunks) || first.State != test.state {
				t.Fatalf("interruption persisted cursor %d/%d and item state %v", step.CursorID, step.UpperID, first.State)
			}
			if got := calls.Load(); got != test.preCalls {
				t.Fatalf("provider requests before restart = %d, want %d", got, test.preCalls)
			}
			before, err := embedding.GetStatus(context.Background())
			requireRecovery(t, err)
			serving, phase := a.ID, model.EmbeddingBuilding
			if test.published {
				serving, phase = b.ID, model.EmbeddingCleaning
			}
			if before.ActiveConfigID != serving || before.Phase != phase {
				t.Fatalf("unexpected durable state before restart: %+v", before)
			}
			store := interruptedStorage{}
			exists, err := store.Matches(context.Background(), book.ID, b.ID, chunks[0].ID, embedding.Fingerprint(chunks[0].SearchText), 2)
			requireRecovery(t, err)
			if exists != (test.preCalls != 0) {
				t.Fatal("interruption left an unexpected KB candidate result")
			}

			// Reopen SQLite in another process. Its startup path must decide
			// what remains from the durable cursor, item state and active ID.
			runRecoveryChild(t, root, b.ID, "resume")
			after, err := embedding.GetStatus(context.Background())
			requireRecovery(t, err)
			if after.ActiveConfigID != b.ID || after.TaskID != 0 {
				t.Fatalf("restart did not finish the original task: %+v", after)
			}
			if got := calls.Load(); got != int64(test.chunks) {
				t.Fatalf("provider requests across crash and recovery = %d, want %d", got, test.chunks)
			}
			for _, chunk := range chunks {
				for _, expected := range []struct {
					id   int64
					keep bool
				}{{a.ID, false}, {b.ID, true}} {
					match, err := store.Matches(context.Background(), book.ID, expected.id, chunk.ID, embedding.Fingerprint(chunk.SearchText), 2)
					requireRecovery(t, err)
					if match != expected.keep {
						t.Fatalf("chunk %d configuration %d after restart: match=%v", chunk.ID, expected.id, match)
					}
				}
			}
		})
	}
}

func openRecoveryDB(t *testing.T) *gorm.DB {
	t.Helper()
	previous := database.DB
	database.Init()
	db := database.DB
	handle, err := db.DB()
	requireRecovery(t, err)
	t.Cleanup(func() {
		database.DB = previous
		_ = handle.Close()
	})
	return db
}

func prepareRecovery(t *testing.T, endpoint string, count int) (*gorm.DB, string, model.EmbeddingConfig, model.EmbeddingConfig, model.KnowledgeBase, []model.DocumentChunk) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("DATA_ROOT", root)
	config.Init()
	db := openRecoveryDB(t)
	requireRecovery(t, database.InitializeFreshAt(db, "0.1.21"))
	requireRecovery(t, db.Transaction(func(tx *gorm.DB) error { return scripts.Convert5(tx, root) }))

	a := model.EmbeddingConfig{Name: "A", BaseURL: endpoint, ModelID: "a", EmbeddingDimension: 2, ProbeStatus: model.EmbeddingProbePassed, Frozen: true}
	b := model.EmbeddingConfig{Name: "B", BaseURL: endpoint, ModelID: "b", EmbeddingDimension: 2, ProbeStatus: model.EmbeddingProbePassed}
	requireRecovery(t, db.Create(&a).Error)
	requireRecovery(t, db.Create(&b).Error)
	requireRecovery(t, db.Model(&model.EmbeddingSettings{}).Where("id=1").Update("active_config_id", a.ID).Error)
	requireRecovery(t, embedding.Restore())
	book := model.KnowledgeBase{Name: "Recovery fixture"}
	requireRecovery(t, kb.CreateKnowledgeBase(&book))
	doc := model.Document{KnowledgeBaseID: book.ID, Status: model.DocumentStatusReady, ActiveRevisionID: 1}
	requireRecovery(t, db.Create(&doc).Error)
	chunks := make([]model.DocumentChunk, count)
	for i := range chunks {
		chunks[i] = model.DocumentChunk{KnowledgeBaseID: book.ID, DocumentID: doc.ID, RevisionID: 1,
			ChunkIndex: i, SearchText: fmt.Sprintf("recovery fixture %d", i)}
	}
	requireRecovery(t, db.CreateInBatches(&chunks, 50).Error)
	store := kb.EmbeddingStorage{}
	for _, chunk := range chunks {
		requireRecovery(t, store.Store(context.Background(), book.ID, a.ID, chunk.ID, embedding.Fingerprint(chunk.SearchText), []float32{1, 0}))
	}
	return db, root, a, b, book, chunks
}

func recoveryProvider(t *testing.T, calls *atomic.Int64) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var payload struct {
			Model string
			Input []string
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		data := make([]map[string]any, len(payload.Input))
		for i := range data {
			v := []float32{0, 1}
			if payload.Model == "a" {
				v = []float32{1, 0}
			}
			data[i] = map[string]any{"index": i, "embedding": v}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	t.Cleanup(server.Close)
	return server
}

func runRecoveryChild(t *testing.T, root string, target int64, point string) {
	t.Helper()
	ctx := t.Context()
	args := []string{"-test.run=^TestEmbeddingRecoveryChild$"}
	if deadline, ok := t.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			t.Fatalf("test deadline reached before starting child %s", point)
		}
		args = append(args, "-test.timeout="+remaining.String())
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, os.Args[0], args...)
	cmd.Env = append(os.Environ(), "DATA_ROOT="+root, recoveryScenario+"="+point, recoveryTarget+"="+strconv.FormatInt(target, 10))
	out, err := cmd.CombinedOutput()
	if point == "resume" && err == nil {
		return
	}
	var exit *exec.ExitError
	if point == "resume" || !errors.As(err, &exit) || exit.ExitCode() != interruptedExit {
		t.Fatalf("child %s: %v\n%s", point, err, out)
	}
}

func requireRecovery(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func waitRecoveryStatus(t *testing.T, ready func(embedding.Status) bool) embedding.Status {
	t.Helper()
	ctx := t.Context()
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	var last embedding.Status
	for {
		status, err := embedding.GetStatus(ctx)
		if err != nil {
			t.Fatalf("read switch status: %v (last status: %+v)", err, last)
		}
		last = status
		if ready(status) {
			return status
		}
		select {
		case <-ctx.Done():
			t.Fatalf("switch did not reach the expected state: %+v", status)
		case <-tick.C:
		}
	}
}
