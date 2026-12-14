package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"qingqiu-world-server/internal/api/response"
	"qingqiu-world-server/internal/database"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/kb/paths"
)

const acceptanceSource = "Sample durable knowledge for the embedding migration."

// TestEmbeddingMigrationAndRelocation starts the current binary twice against
// released-schema data and verifies the replacement vectors through a third start.
func TestEmbeddingMigrationAndRelocation(t *testing.T) {
	root := isolatedServerRoot(t, "qingqiu-embedding-migration-")
	oldRoot := filepath.Join(root, "product")
	var calls atomic.Int64
	provider := acceptanceEmbeddingProvider(t, &calls)
	book, doc, chunkID := seedReleasedEmbeddingData(t, oldRoot, provider.URL)
	base, stop := startIsolatedServer(t, root, oldRoot, "migration")
	var empty model.KnowledgeBase
	acceptanceRequest(t, base, http.MethodGet, "/api/kb/1", nil, &empty)
	if empty.EmbeddingRebuildStatus != model.KnowledgeBaseEmbeddingRebuildReady || empty.VectorCount != 0 {
		t.Fatalf("empty KB after migration: %+v", empty)
	}
	for _, id := range []int64{empty.ID, book.ID} {
		dbPath := filepath.Join(oldRoot, "kb", fmt.Sprint(id), "vectors.db")
		if _, err := os.Stat(dbPath); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("migration called the provider")
	}
	stop()

	relocated := "moved KB 资料 #%"
	newRoot := filepath.Join(root, relocated)
	requireEmbeddingAcceptance(t, os.Rename(oldRoot, newRoot))
	t.Setenv("KB_FLAT_THRESHOLD", "1")
	base, stop = startIsolatedServer(t, root, relocated, "relocated")
	kbRoute := fmt.Sprintf("/api/kb/%d", book.ID)
	docRoute := fmt.Sprintf("%s/documents/%d", kbRoute, doc.ID)
	var moved model.Document
	acceptanceRequest(t, base, http.MethodGet, docRoute, nil, &moved)
	if moved.ActiveRevisionID != doc.ActiveRevisionID || moved.FilePath != paths.Upload(book.ID, "source.txt") {
		t.Fatalf("relocated document: %+v", moved)
	}
	contents, err := os.ReadFile(filepath.Join(newRoot, filepath.FromSlash(moved.FilePath)))
	requireEmbeddingAcceptance(t, err)
	if string(contents) != acceptanceSource {
		t.Fatalf("relocated upload: %q", contents)
	}
	revisionPath := relocatedRevisionPath(t, newRoot, moved.ActiveRevisionID)
	if revisionPath != moved.FilePath {
		t.Fatalf("relocated revision path: %q", revisionPath)
	}
	var grants []struct{ ID int64 }
	acceptanceRequest(t, base, http.MethodGet, kbRoute+"/access", nil, &grants)
	if len(grants) != 1 || grants[0].ID == 0 {
		t.Fatalf("relocated access grants: %+v", grants)
	}
	acceptanceRequest(t, base, http.MethodGet, kbRoute, nil, &book)
	if book.EmbeddingRebuildStatus != model.KnowledgeBaseEmbeddingRebuildRequired {
		t.Fatalf("populated KB lost its rebuild warning: %+v", book)
	}

	if web := os.Getenv("QINGQIU_TEST_EMBEDDING_WEB_DIR"); web != "" {
		runEmbeddingSettingsPreview(t, web, base, provider.URL, stop)
		return
	}

	var candidate model.EmbeddingConfig
	acceptanceRequest(t, base, http.MethodPost, "/api/embedding-configs", map[string]any{
		"name": "Local replacement", "base_url": provider.URL, "model_id": "fixture-b", "requested_dimensions": 3,
	}, &candidate)
	if candidate.ProbeStatus != model.EmbeddingProbePassed {
		t.Fatalf("local fixture probe failed: %+v", candidate.ProbeError)
	}
	acceptanceRequest(t, base, http.MethodPost, fmt.Sprintf("/api/embedding-configs/%d/activate", candidate.ID), nil, nil)
	for {
		var status model.EmbeddingSwitchStatus
		acceptanceRequest(t, base, http.MethodGet, "/api/embedding-configs/status", nil, &status)
		if status.ErrorMessage != "" {
			t.Fatalf("activation failed: %+v", status)
		}
		acceptanceRequest(t, base, http.MethodGet, kbRoute, nil, &book)
		if status.ActiveConfigID == candidate.ID && status.TaskID == 0 && book.IndexType == model.KnowledgeBaseIndexTypeHNSW {
			break
		}
		select {
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		case <-time.After(25 * time.Millisecond):
		}
	}
	stop()
	base, _ = startIsolatedServer(t, root, relocated, "published")
	acceptanceRequest(t, base, http.MethodGet, kbRoute, nil, &book)
	if book.EmbeddingRebuildStatus != model.KnowledgeBaseEmbeddingRebuildReady || book.IndexType != model.KnowledgeBaseIndexTypeHNSW ||
		book.VectorCount != 1 || book.IndexFilePath != paths.Graph(book.ID, candidate.ID) {
		t.Fatalf("restored KB after restart: %+v", book)
	}
	vectorPath := filepath.Join(newRoot, "kb", fmt.Sprint(book.ID), "vectors.db")
	dsn, err := database.SQLiteFileURI(vectorPath, "mode=ro")
	requireEmbeddingAcceptance(t, err)
	vectors, err := sql.Open("sqlite", dsn)
	requireEmbeddingAcceptance(t, err)
	defer vectors.Close()
	var vectorCount int
	requireEmbeddingAcceptance(t, vectors.QueryRow("SELECT COUNT(*) FROM vectors WHERE embedding_config_id = ? AND chunk_id = ? AND length(embedding) = 12",
		candidate.ID, chunkID).Scan(&vectorCount))
	if vectorCount != 1 {
		t.Fatalf("restored vector count: %d", vectorCount)
	}
	acceptanceRequest(t, base, http.MethodDelete, docRoute, nil, nil)
	if _, err := os.Stat(filepath.Join(newRoot, filepath.FromSlash(moved.FilePath))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("delete did not remove relocated upload: %v", err)
	}
}

func relocatedRevisionPath(t *testing.T, root string, revisionID int64) string {
	t.Helper()
	dsn, err := database.SQLiteFileURI(filepath.Join(root, "db", "database.db"), "mode=ro")
	requireEmbeddingAcceptance(t, err)
	db, err := sql.Open("sqlite", dsn)
	requireEmbeddingAcceptance(t, err)
	defer db.Close()
	var path string
	requireEmbeddingAcceptance(t, db.QueryRow("SELECT blob_path FROM document_revisions WHERE id = ?", revisionID).Scan(&path))
	return path
}

func seedReleasedEmbeddingData(t *testing.T, root, providerURL string) (model.KnowledgeBase, model.Document, int64) {
	t.Helper()
	requireEmbeddingAcceptance(t, os.MkdirAll(filepath.Join(root, "db"), 0700))
	requireEmbeddingAcceptance(t, os.WriteFile(filepath.Join(root, "tz.txt"), []byte("UTC"), 0600))
	dsn, err := database.MainSQLiteFileURI(filepath.Join(root, "db", "database.db"))
	requireEmbeddingAcceptance(t, err)
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	requireEmbeddingAcceptance(t, err)
	conn, err := db.DB()
	requireEmbeddingAcceptance(t, err)
	defer conn.Close()
	schema, err := os.ReadFile(filepath.Join("..", "internal", "migration", "testdata", "0.1.21.sql"))
	requireEmbeddingAcceptance(t, err)
	requireEmbeddingAcceptance(t, db.Exec(string(schema)).Error)
	requireEmbeddingAcceptance(t, db.Create(&model.DBVersion{Version: "0.1.21"}).Error)
	stamp := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	requireEmbeddingAcceptance(t, db.Exec("INSERT INTO embedding_configs (name, base_url, model_id, api_key, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)",
		"Legacy fixture", providerURL, "fixture-a", "local-fixture", stamp, stamp).Error)
	requireEmbeddingAcceptance(t, db.Create(&model.KnowledgeBase{ID: 1, Name: "Empty KB"}).Error)
	book := model.KnowledgeBase{ID: 2, Name: "KB with missing legacy vectors", IndexType: model.KnowledgeBaseIndexTypeHNSW, VectorCount: 1}
	requireEmbeddingAcceptance(t, db.Create(&book).Error)
	upload := paths.Upload(book.ID, "source.txt")
	sourcePath := filepath.Join(root, filepath.FromSlash(upload))
	requireEmbeddingAcceptance(t, os.MkdirAll(filepath.Dir(sourcePath), 0700))
	requireEmbeddingAcceptance(t, os.WriteFile(sourcePath, []byte(acceptanceSource), 0600))
	doc := model.Document{KnowledgeBaseID: book.ID, Title: "Sample upload", FilePath: sourcePath, Status: model.DocumentStatusReady, ChunkCount: 1}
	requireEmbeddingAcceptance(t, db.Create(&doc).Error)
	revision := model.DocumentRevision{DocumentID: doc.ID, BlobPath: "../data/" + upload, CanonicalFingerprint: "fixture-source",
		Status: model.DocumentRevisionStatusReady, ProvenanceStatus: model.DocumentRevisionProvenanceVerified}
	requireEmbeddingAcceptance(t, db.Create(&revision).Error)
	doc.ActiveRevisionID = revision.ID
	requireEmbeddingAcceptance(t, db.Model(&doc).UpdateColumn("active_revision_id", revision.ID).Error)
	chunk := model.DocumentChunk{DocumentID: doc.ID, KnowledgeBaseID: book.ID, RevisionID: revision.ID, Content: acceptanceSource, SearchText: acceptanceSource}
	requireEmbeddingAcceptance(t, db.Create(&chunk).Error)
	person := model.Person{Name: "Granted fixture agent", Type: model.PersonTypeAI}
	requireEmbeddingAcceptance(t, db.Create(&person).Error)
	requireEmbeddingAcceptance(t, db.Create(&model.KBAccess{KBID: book.ID, PersonID: person.ID}).Error)
	return book, doc, chunk.ID
}

func acceptanceEmbeddingProvider(t *testing.T, calls *atomic.Int64) *httptest.Server {
	t.Helper()
	preview := os.Getenv("QINGQIU_TEST_EMBEDDING_WEB_DIR") != ""
	var failed atomic.Bool
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req struct {
			Model string
			Input []string
		}
		if r.Method != http.MethodPost || r.URL.Path != "/embeddings" ||
			json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Input) == 0 {
			http.Error(w, "invalid embedding fixture request", http.StatusBadRequest)
			return
		}
		probe := len(req.Input) == 1 && req.Input[0] == "Embedding connection test"
		vector := []float32{1, 0}
		switch req.Model {
		case "fixture-a":
		case "fixture-b":
			vector = []float32{0, 1, 0}
			if preview && !probe {
				select {
				case <-r.Context().Done():
					return
				case <-time.After(3 * time.Second):
				}
			}
		case "fixture-retry":
			if !probe && failed.CompareAndSwap(false, true) {
				http.Error(w, "fixture rebuild failure", http.StatusTooManyRequests)
				return
			}
		default:
			http.Error(w, "unknown fixture model", http.StatusUnprocessableEntity)
			return
		}
		result := make([]map[string]any, len(req.Input))
		for i := range result {
			result[i] = map[string]any{"index": i, "embedding": vector}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": result})
	}))
	t.Cleanup(provider.Close)
	return provider
}

func acceptanceRequest(t *testing.T, base, method, route string, body any, out any) {
	t.Helper()
	var raw []byte
	if body != nil {
		var err error
		raw, err = json.Marshal(body)
		requireEmbeddingAcceptance(t, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, base+route, bytes.NewReader(raw))
	requireEmbeddingAcceptance(t, err)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	requireEmbeddingAcceptance(t, err)
	defer res.Body.Close()
	var envelope struct {
		Code    *int
		Message string
		Data    json.RawMessage
	}
	requireEmbeddingAcceptance(t, json.NewDecoder(res.Body).Decode(&envelope))
	if res.StatusCode != http.StatusOK || envelope.Code == nil || *envelope.Code != response.CodeSuccess {
		t.Fatalf("%s %s: HTTP %d, %s", method, route, res.StatusCode, envelope.Message)
	}
	if out != nil {
		requireEmbeddingAcceptance(t, json.Unmarshal(envelope.Data, out))
	}
}

func requireEmbeddingAcceptance(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Opt-in browser work uses the same migrated data and local provider as the
// automatic check. Serve the Web build and proxy the app API on one free port.
func runEmbeddingSettingsPreview(t *testing.T, web, base, providerURL string, stop func()) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(web, "index.html")); err != nil {
		t.Fatalf("build Web before starting the acceptance preview: %v", err)
	}
	target, err := url.Parse(base)
	requireEmbeddingAcceptance(t, err)
	proxy := httputil.NewSingleHostReverseProxy(target)
	mux := http.NewServeMux()
	for _, path := range []string{"/api/", "/avatars/", "/backgrounds/"} {
		mux.Handle(path, proxy)
	}
	mux.Handle("/", http.FileServer(http.Dir(web)))
	preview := httptest.NewServer(mux)
	fmt.Printf("Embedding settings: %s\nLocal embedding Base URL: %s (fixture-a: 2 dimensions, fixture-b: 3, fixture-retry: 2)\n",
		preview.URL, providerURL)
	ctx, cancel := signal.NotifyContext(t.Context(), os.Interrupt)
	defer cancel()
	<-ctx.Done()
	stop()
	preview.Close()
}
