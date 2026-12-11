// Package kb provides knowledge base management services including document
// processing, vector storage, and retrieval-augmented generation (RAG).
//
// This package is designed as a package-level service: call Start once at
// startup, then use package-level functions (SearchKB, SearchMultiKB, etc.)
// directly. No struct instances need to be created or passed around.
package kb

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"qingqiu-world-server/internal/config"
	"qingqiu-world-server/internal/database"
	applogger "qingqiu-world-server/internal/logger"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/schema"
	"qingqiu-world-server/internal/service/embedding"
	"qingqiu-world-server/internal/service/kb/paths"

	"gorm.io/gorm"
)

const (
	// DefaultSearchTopK is the default number of top results returned by KB search.
	DefaultSearchTopK = 5
)

var (
	managers      map[indexKey]*indexManager
	managersMu    sync.RWMutex
	workerCh      map[int64]chan int64
	workerChMu    sync.Mutex
	workers       *backgroundWorkers
	lifecycleMu   sync.Mutex
	flatThreshold int
)

type backgroundWorkers struct {
	ctx    context.Context
	cancel context.CancelFunc
	ready  bool
	done   sync.WaitGroup
}

// Start restores persisted KB state before any new indexing work is admitted.
// The caller restores the serving embedding configuration before starting KB.
func Start(ctx context.Context, flatThresh int) error {
	lifecycleMu.Lock()
	defer lifecycleMu.Unlock()
	if workers != nil {
		return fmt.Errorf("knowledge base service is already started")
	}
	workerCtx, cancel := context.WithCancel(ctx)
	current := &backgroundWorkers{ctx: workerCtx, cancel: cancel}
	workerChMu.Lock()
	workers = current
	workerCh = make(map[int64]chan int64)
	workerChMu.Unlock()
	managersMu.Lock()
	managers = make(map[indexKey]*indexManager)
	flatThreshold = flatThresh
	managersMu.Unlock()

	db := database.DB.WithContext(ctx)
	// At this point every Switching row belongs to a previous process.
	result := db.Model(&model.KnowledgeBase{}).Where("index_type = ?", model.KnowledgeBaseIndexTypeSwitching).
		Update("index_type", model.KnowledgeBaseIndexTypeFlat)
	if result.Error != nil {
		shutdownKB()
		return fmt.Errorf("reset interrupted KB index builds: %w", result.Error)
	}
	if result.RowsAffected > 0 {
		applogger.Info("Recovered interrupted KB index builds", "count", result.RowsAffected)
	}
	result = db.Model(&model.Document{}).
		Where("status = ?", model.DocumentStatusProcessing).
		Update("status", model.DocumentStatusFailed)
	if result.Error != nil {
		shutdownKB()
		return fmt.Errorf("recover interrupted KB documents: %w", result.Error)
	}
	if result.RowsAffected > 0 {
		applogger.Info("Recovered processing documents", "count", result.RowsAffected)
	}
	recoverReadyInactiveDocuments()
	backfillContentNodeLocators()
	if err := ctx.Err(); err != nil {
		shutdownKB()
		return err
	}
	workerChMu.Lock()
	current.ready = true
	current.done.Go(func() { runRelationMaintenance(current.ctx) })
	workerChMu.Unlock()
	recoverPendingDocuments()
	return nil
}

// recoverPendingDocuments re-enqueues only durable local uploads that were
// accepted before the previous process stopped. A background producer is used
// only at startup so a full per-KB worker channel cannot strand later pending
// documents; it exits when the KB worker context is canceled.
func recoverPendingDocuments() {
	var documents []model.Document
	if err := database.DB.Where("status = ?", model.DocumentStatusPending).
		Order("knowledge_base_id ASC, id ASC").Find(&documents).Error; err != nil {
		applogger.Error("failed to load pending documents for startup recovery", "error", err)
		return
	}
	if len(documents) == 0 {
		return
	}

	byKB := make(map[int64][]int64)
	for _, document := range documents {
		if document.SourceKind != model.DocumentSourceKindLocalUpload {
			markDocumentFailed(document.ID, fmt.Sprintf("Unsupported source kind %d during startup recovery", document.SourceKind))
			applogger.Warn("pending document has unsupported source kind", "kb_id", document.KnowledgeBaseID, "doc_id", document.ID, "source_kind", document.SourceKind)
			continue
		}
		path, err := ResolveDocumentSource(document)
		if err == nil {
			_, err = os.Stat(path)
		}
		if err != nil {
			markDocumentFailed(document.ID, fmt.Sprintf("Local upload is unavailable during startup recovery: %v", err))
			applogger.Warn("pending local upload cannot be re-enqueued", "kb_id", document.KnowledgeBaseID, "doc_id", document.ID, "path", document.FilePath, "error", err)
			continue
		}
		byKB[document.KnowledgeBaseID] = append(byKB[document.KnowledgeBaseID], document.ID)
	}

	queuedCount := 0
	for kbID, documentIDs := range byKB {
		queueRecoveredDocuments(kbID, documentIDs)
		queuedCount += len(documentIDs)
	}
	applogger.Info("Queued pending documents for startup recovery", "document_count", queuedCount, "knowledge_base_count", len(byKB))
}

// queueRecoveredDocuments waits for per-KB queue capacity without blocking startup.
func queueRecoveredDocuments(kbID int64, documentIDs []int64) {
	workerChMu.Lock()
	defer workerChMu.Unlock()
	if workers == nil || !workers.ready || workers.ctx.Err() != nil {
		return
	}
	channel := getWorkerChannelLocked(kbID)
	ctx := workers.ctx
	workers.done.Go(func() {
		for _, documentID := range documentIDs {
			select {
			case <-ctx.Done():
				return
			case channel <- documentID:
				applogger.Debug("re-enqueued pending document", "kb_id", kbID, "doc_id", documentID)
			}
		}
	})
}

// recoverReadyInactiveDocuments restores only a revision whose persisted
// chunks, provenance, and vectors can still be verified. A ready document
// without such a revision is failed rather than made visible with incomplete
// serving artifacts.
func recoverReadyInactiveDocuments() {
	var documents []model.Document
	if err := database.DB.Where("status = ? AND active_revision_id = 0", model.DocumentStatusReady).
		Order("knowledge_base_id ASC, id ASC").Find(&documents).Error; err != nil {
		applogger.Error("failed to load ready inactive documents for startup recovery", "error", err)
		return
	}
	for _, document := range documents {
		if err := activateVerifiedReadyRevision(document); err != nil {
			message := fmt.Sprintf("Ready document recovery failed: %v", err)
			markDocumentFailed(document.ID, message)
			applogger.Error("ready inactive document could not be recovered", "kb_id", document.KnowledgeBaseID, "doc_id", document.ID, "error", err)
		}
	}
	if len(documents) > 0 {
		applogger.Info("Ready inactive document recovery completed", "document_count", len(documents))
	}
}

// activateVerifiedReadyRevision verifies the newest usable revision before it
// becomes visible. It deliberately checks the persisted vector rows rather
// than assuming a non-zero vector marker proves the vector database survived.
func activateVerifiedReadyRevision(document model.Document) error {
	ctx, release, err := embedding.Begin(context.Background())
	if err != nil {
		return err
	}
	defer release()
	var revision model.DocumentRevision
	if err := database.DB.Where("document_id = ? AND status = ? AND provenance_status = ?", document.ID, model.DocumentRevisionStatusReady, model.DocumentRevisionProvenanceVerified).
		Order("id DESC").First(&revision).Error; err != nil {
		return fmt.Errorf("load verified ready revision: %w", err)
	}
	var chunks []model.DocumentChunk
	if err := database.DB.Where("document_id = ? AND revision_id = ? AND deleted = 0", document.ID, revision.ID).
		Order("id ASC").Find(&chunks).Error; err != nil {
		return fmt.Errorf("load revision chunks: %w", err)
	}
	if len(chunks) == 0 {
		return fmt.Errorf("verified revision %d has no active chunks", revision.ID)
	}
	manager, err := getOrCreateIndexManager(ctx, document.KnowledgeBaseID)
	if err != nil {
		return fmt.Errorf("load vector index: %w", err)
	}
	for _, chunk := range chunks {
		if chunk.VectorID == 0 {
			return fmt.Errorf("chunk %d has no persisted vector marker", chunk.ID)
		}
		vector, err := manager.GetVector(chunk.ID)
		if err != nil {
			return fmt.Errorf("verify vector for chunk %d: %w", chunk.ID, err)
		}
		if len(vector) == 0 {
			return fmt.Errorf("verify vector for chunk %d: vector is empty", chunk.ID)
		}
	}
	if err := database.DB.Transaction(func(tx *gorm.DB) error {
		result := tx.Model(&model.Document{}).Where("id = ? AND status = ? AND active_revision_id = 0", document.ID, model.DocumentStatusReady).
			Update("active_revision_id", revision.ID)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return fmt.Errorf("document visibility changed during recovery")
		}
		return RecordDocumentVectorChanges(tx, document.ID, revision.ID)
	}); err != nil {
		return fmt.Errorf("activate verified revision: %w", err)
	}
	if err := updateBM25ForDocument(document.KnowledgeBaseID, document.ID); err != nil {
		return fmt.Errorf("restore BM25 visibility: %w", err)
	}
	applogger.Info("Activated verified ready revision during startup recovery", "kb_id", document.KnowledgeBaseID, "doc_id", document.ID, "revision_id", revision.ID)
	return nil
}

// CreateKnowledgeBase creates a new knowledge base with its storage directories.
func CreateKnowledgeBase(kb *model.KnowledgeBase) error {
	var kbDir string
	createdDir := false
	err := database.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(kb).Error; err != nil {
			return fmt.Errorf("failed to create knowledge base: %w", err)
		}

		kbRoot := config.Get().GetKBDir()
		if err := os.MkdirAll(kbRoot, 0755); err != nil {
			return fmt.Errorf("failed to create kb root: %w", err)
		}
		kbDir = filepath.Join(kbRoot, fmt.Sprintf("%d", kb.ID))
		// Own only a newly created ID directory; an existing directory may
		// contain earlier user data and must not be removed on failure.
		if err := os.Mkdir(kbDir, 0755); err != nil {
			return fmt.Errorf("failed to create kb directory: %w", err)
		}
		createdDir = true
		if err := os.Mkdir(filepath.Join(kbDir, "files"), 0755); err != nil {
			return fmt.Errorf("failed to create kb files directory: %w", err)
		}

		if err := createVectorsDB(filepath.Join(kbDir, "vectors.db")); err != nil {
			return fmt.Errorf("failed to create vectors database: %w", err)
		}
		kb.IndexFilePath = paths.Graph(kb.ID, 0)
		if err := tx.Model(kb).Update("index_file_path", kb.IndexFilePath).Error; err != nil {
			return fmt.Errorf("failed to update index file path: %w", err)
		}
		return nil
	})
	if err != nil && createdDir {
		if cleanupErr := os.RemoveAll(kbDir); cleanupErr != nil {
			return fmt.Errorf("%w; failed to remove incomplete kb directory %q: %v", err, kbDir, cleanupErr)
		}
	}
	return err
}

// getOrCreateIndexManager returns the indexManager for a knowledge base,
// loading it lazily on first access.
func getOrCreateIndexManager(ctx context.Context, kbID int64) (*indexManager, error) {
	storageLifecycle.Lock()
	defer storageLifecycle.Unlock()
	return indexFor(kbID, embedding.ConfigID(ctx))
}

func indexFor(kbID, configID int64) (*indexManager, error) {
	key := indexKey{kbID, configID}
	managersMu.RLock()
	m, ok := managers[key]
	managersMu.RUnlock()
	if ok {
		return m, nil
	}

	managersMu.Lock()
	defer managersMu.Unlock()

	if m, ok = managers[key]; ok {
		return m, nil
	}

	var kb model.KnowledgeBase
	if err := database.DB.First(&kb, kbID).Error; err != nil {
		return nil, fmt.Errorf("knowledge base not found: %w", err)
	}

	location := paths.Graph(kbID, configID)
	kind := kb.IndexType
	resetMode := kb.IndexFilePath != location || kind == model.KnowledgeBaseIndexTypeSwitching
	if resetMode {
		kind = model.KnowledgeBaseIndexTypeFlat
	}
	m = newIndexManager(kind, graphPath(kbID, configID), vectorPath(kbID), kbID, flatThreshold)
	m.configID = configID
	if err := m.Load(); err != nil {
		return nil, fmt.Errorf("failed to load index manager: %w", err)
	}
	if (configID != 0 || embedding.Managed()) && resetMode {
		// The persisted mode describes the active configuration. A retired
		// configuration can finish loading, but cannot reset the new one's mode.
		if err := m.indexStateQuery().Updates(map[string]any{"index_type": kind, "index_file_path": location}).Error; err != nil {
			m.Close()
			return nil, fmt.Errorf("store active KB index mode: %w", err)
		}
	}

	managers[key] = m
	return m, nil
}

func releaseindexManager(kbID int64) {
	managersMu.Lock()
	defer managersMu.Unlock()
	for key, manager := range managers {
		if key.kbID == kbID {
			manager.Close()
			delete(managers, key)
		}
	}
}

// SubmitDocument queues a document without blocking an HTTP handler forever.
// A full queue is returned to the caller so the pending document can be
// retried instead of silently disappearing behind a blocked request.
func SubmitDocument(docID int64) error {
	kbID, err := getDocumentKBID(docID)
	if err != nil {
		return err
	}

	workerChMu.Lock()
	defer workerChMu.Unlock()
	if workers == nil || !workers.ready || workers.ctx.Err() != nil {
		return fmt.Errorf("knowledge base document worker is stopped")
	}
	ch := getWorkerChannelLocked(kbID)
	select {
	case ch <- docID:
		return nil
	default:
		return fmt.Errorf("knowledge base processing queue is full")
	}
}

// getDocumentKBID resolves a document's KB and returns a logged caller error
// rather than treating missing data as an implicit zero-value KB.
func getDocumentKBID(docID int64) (int64, error) {
	var doc model.Document
	if err := database.DB.Select("knowledge_base_id").First(&doc, docID).Error; err != nil {
		return 0, fmt.Errorf("load document %d knowledge base: %w", docID, err)
	}
	return doc.KnowledgeBaseID, nil
}

// getWorkerChannelLocked registers a per-KB worker before Shutdown can wait
// for all workers. The caller holds workerChMu and checks the worker context.
func getWorkerChannelLocked(kbID int64) chan int64 {
	if ch, ok := workerCh[kbID]; ok {
		return ch
	}
	ch := make(chan int64, 64)
	workerCh[kbID] = ch
	ctx := workers.ctx
	workers.done.Go(func() { worker(ctx, kbID, ch) })
	return ch
}

func worker(ctx context.Context, kbID int64, ch <-chan int64) {
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case docID := <-ch:
			if ctx.Err() == nil {
				processDocument(ctx, kbID, docID)
			}
		}
	}
}

func processDocument(ctx context.Context, kbID, docID int64) {
	applogger.Info("Processing document", "kb_id", kbID, "doc_id", docID)

	var doc model.Document
	if err := database.DB.First(&doc, docID).Error; err != nil {
		applogger.Error("Document not found", "doc_id", docID, "error", err)
		return
	}
	if doc.Status != model.DocumentStatusPending {
		applogger.Warn("Skipped queued document with unexpected status", "kb_id", kbID, "doc_id", docID, "status", doc.Status)
		return
	}
	if doc.SourceKind != model.DocumentSourceKindLocalUpload {
		message := fmt.Sprintf("Unsupported source kind %d", doc.SourceKind)
		markDocumentFailed(docID, message)
		applogger.Warn("Rejected queued document with unsupported source kind", "kb_id", kbID, "doc_id", docID, "source_kind", doc.SourceKind)
		return
	}

	var kb model.KnowledgeBase
	if err := database.DB.First(&kb, kbID).Error; err != nil {
		applogger.Error("Knowledge base not found", "kb_id", kbID, "error", err)
		return
	}

	if !embedding.Available() {
		if err := database.DB.Model(&model.Document{}).Where("id = ?", docID).Updates(map[string]interface{}{
			"status":        model.DocumentStatusFailed,
			"error_message": "Embedding config not found",
		}).Error; err != nil {
			applogger.Error("failed to mark document as failed", "doc_id", docID, "error", err)
		}
		return
	}

	processor := newDocumentProcessor(nil)
	var release func()
	defer func() {
		if release != nil {
			release()
		}
	}()
	processor.bindEmbedding = func(unbound context.Context) (context.Context, error) {
		var err error
		ctx, release, err = embedding.Begin(unbound)
		return ctx, err
	}

	revision, err := processor.Process(ctx, kbID, &doc)
	if err != nil {
		applogger.Error("Document processing failed", "doc_id", docID, "error", err)
		return
	}

	if err := addVectorsToIndex(ctx, kbID, docID); err != nil {
		markDocumentFailed(docID, fmt.Sprintf("Serving vector index update failed: %v", err))
		return
	}
	if err := updateBM25ForDocument(kbID, docID); err != nil {
		markDocumentFailed(docID, fmt.Sprintf("Serving BM25 update failed: %v", err))
		return
	}
	if err := database.DB.Transaction(func(tx *gorm.DB) error {
		if revision.ProvenanceStatus != model.DocumentRevisionProvenanceVerified {
			return fmt.Errorf("revision provenance is not verified")
		}
		result := tx.Model(&model.DocumentRevision{}).Where("id = ? AND provenance_status = ?", revision.ID, model.DocumentRevisionProvenanceVerified).Updates(map[string]interface{}{
			"status":        model.DocumentRevisionStatusReady,
			"error_message": "",
		})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return fmt.Errorf("revision provenance verification was lost before activation")
		}
		update := tx.Model(&model.Document{}).Where("id = ? AND status = ?", docID, model.DocumentStatusProcessing).Updates(map[string]interface{}{
			"status": model.DocumentStatusReady, "error_message": "", "active_revision_id": revision.ID,
		})
		if update.Error != nil {
			return update.Error
		}
		if update.RowsAffected != 1 {
			return fmt.Errorf("document is no longer processing")
		}
		return RecordDocumentVectorChanges(tx, docID, revision.ID)
	}); err != nil {
		processor.updateRevisionStatus(revision.ID, model.DocumentRevisionStatusFailed, fmt.Sprintf("Activation failed: %v", err))
		markDocumentFailed(docID, fmt.Sprintf("Revision activation failed: %v", err))
		applogger.Error("failed to activate document revision after serving indexes updated", "kb_id", kbID, "doc_id", docID, "revision_id", revision.ID, "error", err)
		return
	}
	if err := MarkRelationsStaleForSupersededDocumentRevisions(docID, revision.ID, "document active revision changed"); err != nil {
		applogger.Error("failed to mark superseded document relations stale", "kb_id", kbID, "doc_id", docID, "revision_id", revision.ID, "error", err)
	}
	applogger.Info("Document revision activated after serving indexes updated", "kb_id", kbID, "doc_id", docID, "revision_id", revision.ID)
}

// markDocumentFailed records a serving-path failure so callers never observe
// a ready document whose BM25 or vector index update did not complete.
func markDocumentFailed(docID int64, message string) {
	if err := database.DB.Model(&model.Document{}).Where("id = ?", docID).Updates(map[string]interface{}{
		"status":        model.DocumentStatusFailed,
		"error_message": message,
	}).Error; err != nil {
		applogger.Error("failed to mark document as failed", "doc_id", docID, "error", err)
	}
}

// addVectorsToIndex loads newly created vectors for a document and adds them
// to the indexManager's in-memory index (HNSW graph or pending queue).
func addVectorsToIndex(ctx context.Context, kbID, docID int64) error {
	mgr, err := getOrCreateIndexManager(ctx, kbID)
	if err != nil {
		return fmt.Errorf("get index manager: %w", err)
	}

	var chunkIDs []int64
	if err := database.DB.Model(&model.DocumentChunk{}).Where("document_id = ?", docID).Pluck("id", &chunkIDs).Error; err != nil {
		return fmt.Errorf("load document chunk IDs: %w", err)
	}
	if len(chunkIDs) == 0 {
		return fmt.Errorf("document has no chunks")
	}

	for _, chunkID := range chunkIDs {
		embedding, err := mgr.GetVector(chunkID)
		if err != nil {
			return fmt.Errorf("load vector for chunk %d: %w", chunkID, err)
		}
		if embedding == nil {
			return fmt.Errorf("missing persisted vector for chunk %d", chunkID)
		}
		if err := mgr.AddToIndex(uint64(chunkID), embedding); err != nil {
			return fmt.Errorf("add vector for chunk %d: %w", chunkID, err)
		}
	}
	return nil
}

// Shutdown stops admission and waits for KB workers before closing indexes.
// Queued documents remain pending in the database for the next startup.
func Shutdown() {
	lifecycleMu.Lock()
	defer lifecycleMu.Unlock()
	shutdownKB()
}

func shutdownKB() {
	workerChMu.Lock()
	current := workers
	if current != nil {
		current.cancel()
		workers = nil
		workerCh = nil
	}
	workerChMu.Unlock()
	if current == nil {
		return
	}
	current.done.Wait()
	managersMu.Lock()
	for _, m := range managers {
		m.Close()
	}
	managers = make(map[indexKey]*indexManager)
	managersMu.Unlock()
	releaseAllBM25Indexes()
}

// SearchKB searches within a single knowledge base.
func SearchKB(ctx context.Context, kbID int64, query string, topK int) ([]schema.SearchResult, error) {
	return searchKB(ctx, kbID, query, topK)
}

// SearchMultiKB searches across multiple knowledge bases.
func SearchMultiKB(ctx context.Context, kbIDs []int64, query string, topK int) ([]schema.SearchResult, error) {
	return searchMultiKB(ctx, kbIDs, query, topK, "")
}

func createVectorsDB(path string) error {
	store, err := newVectorStore(path)
	if err != nil {
		return err
	}
	store.Close()
	return nil
}
