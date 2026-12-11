package kb

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"qingqiu-world-server/internal/config"
	"qingqiu-world-server/internal/database"
	"qingqiu-world-server/internal/migration/dev/unreleased/scripts"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/embedding"
	"qingqiu-world-server/internal/service/kb/paths"

	"gorm.io/gorm"
)

func TestQueuedDocumentUsesPublishedConfigAndIgnoresDuplicateGraphRequests(t *testing.T) {
	if runIsolatedKBAcceptance(t) {
		return
	}
	type request struct {
		model string
		size  int
	}
	requests := make(chan request, 64)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Model string
			Input []string
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
			return
		}
		requests <- request{model: payload.Model, size: len(payload.Input)}
		data := make([]map[string]any, len(payload.Input))
		for i := range data {
			data[i] = map[string]any{"index": i, "embedding": []float32{0, 1}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer provider.Close()

	db := initializeKBAcceptance(t, 1)
	a := model.EmbeddingConfig{BaseURL: provider.URL, ModelID: "a", EmbeddingDimension: 2, ProbeStatus: model.EmbeddingProbePassed, Frozen: true}
	b := model.EmbeddingConfig{BaseURL: provider.URL, ModelID: "b", EmbeddingDimension: 2, ProbeStatus: model.EmbeddingProbePassed}
	mustKBAcceptance(t, db.Create(&a).Error)
	mustKBAcceptance(t, db.Create(&b).Error)
	mustKBAcceptance(t, db.Model(&model.EmbeddingSettings{}).Where("id=1").Update("active_config_id", a.ID).Error)
	mustKBAcceptance(t, embedding.Restore())
	book, doc := newAcceptanceDocument(t, db, strings.Repeat("The amber telescope maps polar stars. ", 185))
	// Keep the actual SubmitDocument queue but let the test control dequeue.
	queue := make(chan int64, 1)
	workerCh[book.ID] = queue
	mustKBAcceptance(t, SubmitDocument(doc.ID))
	ctx := runKBAcceptanceCoordinator(t)
	_, err := embedding.Activate(ctx, b.ID)
	mustKBAcceptance(t, err)
	waitKBAcceptance(t, ctx, func() bool {
		status, err := embedding.GetStatus(ctx)
		mustKBAcceptance(t, err)
		return status.ActiveConfigID == b.ID && status.TaskID == 0
	})
	// Adjust the serving configuration after publication, before the queued
	// document's operation begins.
	const batchSize = 2
	_, err = embedding.UpdateBatchSize(ctx, b.ID, batchSize)
	mustKBAcceptance(t, err)
	select {
	case id := <-queue:
		if id != doc.ID {
			t.Fatalf("queued document id = %d, want %d", id, doc.ID)
		}
		processDocument(ctx, book.ID, id)
	default:
		t.Fatal("publication lost the queued document")
	}
	mustKBAcceptance(t, db.First(&doc, doc.ID).Error)
	if doc.Status != model.DocumentStatusReady || doc.ActiveRevisionID == 0 {
		t.Fatalf("queued document not Ready after publication: %s", doc.ErrorMessage)
	}
	var chunks []model.DocumentChunk
	mustKBAcceptance(t, db.Where("document_id=? AND revision_id=?", doc.ID, doc.ActiveRevisionID).Order("chunk_index").Find(&chunks).Error)
	if len(chunks) <= batchSize {
		t.Fatalf("fixture produced only %d chunks, want more than a batch", len(chunks))
	}
	for remaining := len(chunks); remaining > 0; remaining -= batchSize {
		want := request{model: "b", size: min(remaining, batchSize)}
		select {
		case actual := <-requests:
			if actual != want {
				t.Fatalf("queued document request = %+v, want %+v", actual, want)
			}
		default:
			t.Fatal("processing did not send all document batches")
		}
	}
	select {
	case actual := <-requests:
		t.Fatalf("processing sent an extra request: %+v", actual)
	default:
	}
	chunk := chunks[0]
	store := EmbeddingStorage{}
	for _, id := range []int64{a.ID, b.ID} {
		match, err := store.Matches(ctx, book.ID, id, chunk.ID, embedding.Fingerprint(chunk.SearchText), 2)
		mustKBAcceptance(t, err)
		if match != (id == b.ID) {
			t.Fatalf("wrong ownership for queued document vector in configuration %d", id)
		}
	}
	waitKBAcceptance(t, ctx, func() bool {
		mustKBAcceptance(t, db.First(&book, book.ID).Error)
		return book.IndexType == model.KnowledgeBaseIndexTypeHNSW && book.IndexFilePath == paths.Graph(book.ID, b.ID)
	})
	manager, err := indexFor(book.ID, b.ID)
	mustKBAcceptance(t, err)
	if _, err := manager.Search([]float32{1, 0, 0}, 1); err == nil {
		t.Fatal("search accepted a query whose dimension differs from the stored vectors")
	}
	manager.mu.RLock()
	graph := manager.graph
	manager.mu.RUnlock()
	for _, id := range []int64{b.ID, a.ID, b.ID} {
		mustKBAcceptance(t, requestKBGraph(book.ID, id))
	}
	manager.mu.RLock()
	unchanged := manager.indexType == model.KnowledgeBaseIndexTypeHNSW && manager.graph == graph
	manager.mu.RUnlock()
	if !unchanged {
		t.Fatal("duplicate or retired graph request replaced the active graph")
	}
	if _, err := os.Stat(graphPath(book.ID, a.ID)); !os.IsNotExist(err) {
		t.Fatalf("retired graph request recreated its file: %v", err)
	}

	// There are now active KB chunks. The next switch must rebuild and clean
	// those vectors through the shared SQLite opener with the relative DATA_ROOT.
	_, err = embedding.Activate(ctx, a.ID)
	mustKBAcceptance(t, err)
	waitKBAcceptance(t, ctx, func() bool {
		status, err := embedding.GetStatus(ctx)
		mustKBAcceptance(t, err)
		return status.ActiveConfigID == a.ID && status.TaskID == 0
	})
	for _, id := range []int64{a.ID, b.ID} {
		match, err := store.Matches(ctx, book.ID, id, chunk.ID, embedding.Fingerprint(chunk.SearchText), 2)
		mustKBAcceptance(t, err)
		if match != (id == a.ID) {
			t.Fatalf("relative-root switch left incorrect vectors for configuration %d", id)
		}
	}
}

func initializeKBAcceptance(t *testing.T, threshold int) *gorm.DB {
	t.Helper()
	root := t.TempDir()
	serverDir := filepath.Join(root, "server")
	mustKBAcceptance(t, os.Mkdir(serverDir, 0700))
	t.Chdir(serverDir)
	t.Setenv("DATA_ROOT", filepath.Join("..", "data"))
	config.Init()
	previous := database.DB
	database.Init()
	db := database.DB
	handle, err := db.DB()
	mustKBAcceptance(t, err)
	t.Cleanup(func() {
		database.DB = previous
		_ = handle.Close()
	})
	mustKBAcceptance(t, database.InitializeFreshAt(db, "0.1.21"))
	mustKBAcceptance(t, db.Transaction(func(tx *gorm.DB) error { return scripts.Convert5(tx, filepath.Join(root, "data")) }))
	mustKBAcceptance(t, Start(context.Background(), threshold))
	t.Cleanup(Shutdown)
	return db
}

// The application initializes the embedding runtime once for a process.
// Use a child so legacy KB tests keep their independent, unmanaged fixtures.
func runIsolatedKBAcceptance(t *testing.T) bool {
	t.Helper()
	const child = "QINGQIU_KB_ACCEPTANCE_CHILD"
	if os.Getenv(child) == t.Name() {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
	cmd.Env = append(os.Environ(), child+"="+t.Name())
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("isolated KB acceptance: %v\n%s", err, out)
	}
	t.Logf("isolated KB acceptance:\n%s", out)
	return true
}

func newAcceptanceDocument(t *testing.T, db *gorm.DB, text string) (model.KnowledgeBase, model.Document) {
	t.Helper()
	book := model.KnowledgeBase{Name: "Embedding acceptance"}
	mustKBAcceptance(t, CreateKnowledgeBase(&book))
	mustKBAcceptance(t, db.Model(&book).Update("keyword_ratio", 0).Error)
	doc := model.Document{KnowledgeBaseID: book.ID, Title: "acceptance.txt", FilePath: paths.Upload(book.ID, "acceptance.txt"),
		FileType: ".txt", FileSize: int64(len(text)), Status: model.DocumentStatusPending}
	file, err := ResolveDocumentSource(doc)
	mustKBAcceptance(t, err)
	mustKBAcceptance(t, os.WriteFile(file, []byte(text), 0600))
	mustKBAcceptance(t, db.Create(&doc).Error)
	return book, doc
}

func runKBAcceptanceCoordinator(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	done := make(chan struct{})
	go func() {
		defer close(done)
		embedding.Run(ctx, EmbeddingStorage{}, nil)
	}()
	t.Cleanup(func() { cancel(); <-done })
	return ctx
}

func waitKBAcceptance(t *testing.T, ctx context.Context, ready func() bool) {
	t.Helper()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for !ready() {
		select {
		case <-ctx.Done():
			t.Fatal("KB acceptance did not reach the expected state")
		case <-ticker.C:
		}
	}
}

func mustKBAcceptance(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
