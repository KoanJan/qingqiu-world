package kb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"

	"qingqiu-world-server/internal/config"
	"qingqiu-world-server/internal/database"
	applogger "qingqiu-world-server/internal/logger"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/embedding"
	"qingqiu-world-server/internal/service/kb/paths"
	"qingqiu-world-server/internal/service/vectorutils"

	"gorm.io/gorm"
)

type indexKey struct{ kbID, configID int64 }

func graphPath(kbID, configID int64) string {
	return filepath.Join(config.Get().DataRoot, filepath.FromSlash(paths.Graph(kbID, configID)))
}

func vectorPath(kbID int64) string {
	return filepath.Join(config.Get().GetKBDir(), fmt.Sprint(kbID), "vectors.db")
}

func openExistingVectors(path string, configID int64) (*vectorStore, error) {
	dsn, err := database.SQLiteFileURI(path, "mode=rw&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, fmt.Errorf("resolve KB vector database URI: %w", err)
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open KB vector database %q: %w", path, err)
	}
	if err = db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("open KB vector database %q: %w", path, err)
	}
	return &vectorStore{db: db, configID: configID}, nil
}

var storageLifecycle sync.Mutex

func storeDocumentVectors(ctx context.Context, kbID int64, entries []vectorEntry) error {
	storageLifecycle.Lock()
	defer storageLifecycle.Unlock()
	vs, err := openExistingVectors(vectorPath(kbID), embedding.ConfigID(ctx))
	if err != nil {
		return err
	}
	defer vs.Close()
	return vs.InsertBatch(entries)
}

// EmbeddingStorage exposes the per-KB storage and index lifecycle to the switch coordinator.
type EmbeddingStorage struct{}

func (EmbeddingStorage) Store(ctx context.Context, kbID, configID, chunkID int64, fingerprint string, vector []float32) error {
	storageLifecycle.Lock()
	defer storageLifecycle.Unlock()
	vs, err := openExistingVectors(vectorPath(kbID), configID)
	if err != nil {
		return err
	}
	defer vs.Close()
	if len(vector) == 0 {
		_, err = vs.db.ExecContext(ctx, "DELETE FROM vectors WHERE embedding_config_id=? AND chunk_id=?", configID, chunkID)
	} else {
		_, err = vs.db.ExecContext(ctx, `INSERT INTO vectors (embedding_config_id,chunk_id,source_fingerprint,embedding)
		VALUES (?,?,?,?) ON CONFLICT(embedding_config_id,chunk_id) DO UPDATE SET source_fingerprint=excluded.source_fingerprint,embedding=excluded.embedding`,
			configID, chunkID, fingerprint, vectorutils.Float32SliceToBlob(vector))
	}
	return err
}

func (EmbeddingStorage) Matches(ctx context.Context, kbID, configID, chunkID int64, fingerprint string, dimension int) (bool, error) {
	storageLifecycle.Lock()
	defer storageLifecycle.Unlock()
	vs, err := openExistingVectors(vectorPath(kbID), configID)
	if err != nil {
		return false, err
	}
	defer vs.Close()
	var blob []byte
	err = vs.db.QueryRowContext(ctx, "SELECT embedding FROM vectors WHERE embedding_config_id=? AND chunk_id=? AND source_fingerprint=?", configID, chunkID, fingerprint).Scan(&blob)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || len(blob) != dimension*4 {
		return false, err
	}
	nonzero := false
	for _, component := range vectorutils.BlobToFloat32Slice(blob) {
		if math.IsNaN(float64(component)) || math.IsInf(float64(component), 0) {
			return false, nil
		}
		nonzero = nonzero || component != 0
	}
	return nonzero, nil
}

func (EmbeddingStorage) Clean(ctx context.Context, kbID, configID int64) error {
	storageLifecycle.Lock()
	defer storageLifecycle.Unlock()
	managersMu.Lock()
	key := indexKey{kbID, configID}
	if m := managers[key]; m != nil {
		m.Close()
		delete(managers, key)
	}
	managersMu.Unlock()
	vs, err := openExistingVectors(vectorPath(kbID), configID)
	if err != nil {
		return err
	}
	defer vs.Close()
	if _, err = vs.db.ExecContext(ctx, "DELETE FROM vectors WHERE embedding_config_id=?", configID); err != nil {
		return err
	}
	for _, path := range []string{graphPath(kbID, configID), graphPath(kbID, configID) + ".tmp"} {
		if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// CompleteLegacyVectorRecovery clears the migration warning in the same
// transaction that publishes complete replacement vectors.
func (EmbeddingStorage) CompleteLegacyVectorRecovery(tx *gorm.DB) error {
	activeChunks := tx.Table("document_chunks AS c").Select("COUNT(*)").
		Joins("JOIN documents AS d ON d.id = c.document_id").
		Where("c.knowledge_base_id = knowledge_bases.id AND c.deleted = 0 AND c.revision_id = d.active_revision_id AND d.status = ?",
			model.DocumentStatusReady)
	return tx.Model(&model.KnowledgeBase{}).
		Where("embedding_rebuild_status = ?", model.KnowledgeBaseEmbeddingRebuildRequired).
		UpdateColumns(map[string]any{
			"embedding_rebuild_status": model.KnowledgeBaseEmbeddingRebuildReady,
			"embedding_rebuild_error":  "",
			"vector_count":             gorm.Expr("(?)", activeChunks),
			"deleted_count":            0,
		}).Error
}

// RequestHNSWBuild lets each active KB manager apply its own build policy.
func (EmbeddingStorage) RequestHNSWBuild(configID int64) {
	workerChMu.Lock()
	defer workerChMu.Unlock()
	if workers == nil || !workers.ready || workers.ctx.Err() != nil {
		return
	}
	ctx := workers.ctx
	workers.done.Go(func() {
		var ids []int64
		if err := database.DB.WithContext(ctx).Model(&model.KnowledgeBase{}).Pluck("id", &ids).Error; err != nil {
			applogger.Error("Read knowledge bases for graph build", "config_id", configID, "error", err)
			return
		}
		for _, id := range ids {
			if ctx.Err() != nil || embedding.ActiveConfigID() != configID {
				return
			}
			if err := requestKBGraph(id, configID); err != nil {
				applogger.Error("Prepare KB graph build", "kb_id", id, "error", err)
			}
		}
	})
}

func requestKBGraph(kbID, configID int64) error {
	storageLifecycle.Lock()
	defer storageLifecycle.Unlock()
	if embedding.ActiveConfigID() != configID {
		return nil
	}
	m, err := indexFor(kbID, configID)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.loaded && !m.closing && m.indexType == model.KnowledgeBaseIndexTypeFlat {
		m.checkFlatToHNSW()
	}
	return nil
}

// RecordDocumentVectorChanges describes revisions in the document's transaction.
// A zero active revision removes all of its chunks from the candidate index.
func RecordDocumentVectorChanges(tx *gorm.DB, docID, activeRevision int64) error {
	if !embedding.Managed() {
		return nil
	}
	var chunks []model.DocumentChunk
	if err := tx.Select("id", "knowledge_base_id", "revision_id", "deleted").Where("document_id=?", docID).Find(&chunks).Error; err != nil {
		return err
	}
	return embedding.RecordKBChunks(tx, chunks, activeRevision)
}
