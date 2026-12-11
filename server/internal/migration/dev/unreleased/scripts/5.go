package scripts

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"qingqiu-world-server/internal/database"
	applogger "qingqiu-world-server/internal/logger"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/kb/paths"

	"gorm.io/gorm"
)

// Convert5 isolates historical vectors with configuration zero. Activation of a
// verified configuration rebuilds them from their authoritative sources.
func Convert5(tx *gorm.DB, dataRoot string) error {
	if err := tx.AutoMigrate(&model.EmbeddingConfig{}, &model.EmbeddingSettings{},
		&model.EmbeddingSwitchTask{}, &model.EmbeddingRebuildScan{}, &model.EmbeddingRebuildItem{},
		&model.DailyMemoryVector{}, &model.CognitiveMemoryVector{}, &model.CognitiveMemoryVersionVector{}); err != nil {
		return err
	}
	settings := model.EmbeddingSettings{ID: 1}
	var legacy model.EmbeddingConfig
	// The previous server selected the first row, including when there were
	// several saved rows. Keep that connection without attesting to its vectors.
	if err := tx.First(&legacy).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	if legacy.ID != 0 && strings.TrimSpace(legacy.ModelID) != "" && strings.TrimSpace(legacy.APIKey) != "" {
		settings.LegacyConfigID = legacy.ID
		if err := tx.Model(&legacy).UpdateColumn("frozen", true).Error; err != nil {
			return err
		}
	}
	if err := tx.Create(&settings).Error; err != nil {
		return err
	}
	for _, vector := range []struct {
		table, source string
		entity        any
	}{
		{"event_vectors", "event_id", &model.EventVector{}},
		{"agent_experience_vectors", "experience_id", &model.AgentExperienceVector{}},
		{"public_experience_vectors", "experience_id", &model.PublicExperienceVector{}},
	} {
		legacy := vector.table + "_legacy_5"
		if err := tx.Exec("ALTER TABLE " + vector.table + " RENAME TO " + legacy).Error; err != nil {
			return err
		}
		if err := tx.Migrator().CreateTable(vector.entity); err != nil {
			return err
		}
		if err := tx.Exec(fmt.Sprintf(
			"INSERT INTO %s (%s, embedding_config_id, source_fingerprint, embedding, created_at) SELECT %s,0,'',embedding,created_at FROM %s",
			vector.table, vector.source, vector.source, legacy)).Error; err != nil {
			return err
		}
		if err := tx.Exec("DROP TABLE " + legacy).Error; err != nil {
			return err
		}
	}
	for _, query := range []string{
		"INSERT INTO daily_memory_vectors SELECT 0, id, '', embedding FROM daily_memories WHERE length(embedding) > 0",
		"INSERT INTO cognitive_memory_vectors SELECT 0, id, '', embedding FROM cognitive_memories WHERE length(embedding) > 0",
		"UPDATE daily_memories SET embedding = X''",
		"UPDATE cognitive_memories SET embedding = X''",
	} {
		if err := tx.Exec(query).Error; err != nil {
			return err
		}
	}
	if settings.LegacyConfigID != 0 {
		// The old writer committed the current impression vector and revision
		// together. Keep that pairing only in the legacy namespace.
		if err := tx.Exec(`INSERT INTO cognitive_memory_version_vectors
			(embedding_config_id,cognitive_memory_version_id,source_fingerprint,embedding)
			SELECT 0,v.id,'',m.impression_embedding FROM cognitive_memories m
			JOIN cognitive_memory_versions v ON v.id=(SELECT id FROM cognitive_memory_versions
				WHERE memory_id=m.id ORDER BY revision DESC LIMIT 1)
			WHERE length(m.impression_embedding)>0`).Error; err != nil {
			return err
		}
	}
	var ids []int64
	if err := tx.Model(&model.KnowledgeBase{}).Pluck("id", &ids).Error; err != nil {
		return err
	}
	for _, id := range ids {
		path := filepath.Join(dataRoot, "kb", fmt.Sprint(id), "vectors.db")
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			if err := restoreMissingKBVectors5(tx, id, path); err != nil {
				return fmt.Errorf("initialize missing knowledge base %d vector database: %w", id, err)
			}
			continue
		} else if err != nil {
			return fmt.Errorf("inspect knowledge base %d vector database: %w", id, err)
		}
		if err := migrateKBVectors5(path); err != nil {
			return fmt.Errorf("migrate knowledge base %d vectors: %w", id, err)
		}
	}
	return nil
}

const vectorTable5 = `CREATE TABLE vectors (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	chunk_id INTEGER NOT NULL,
	embedding_config_id INTEGER NOT NULL DEFAULT 0,
	source_fingerprint TEXT NOT NULL DEFAULT '',
	embedding BLOB NOT NULL,
	created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
	UNIQUE (embedding_config_id, chunk_id)
)`

// restoreMissingKBVectors5 repairs the store inside the migration-owned data copy.
func restoreMissingKBVectors5(tx *gorm.DB, kbID int64, path string) error {
	var hasDocuments bool
	if err := tx.Raw("SELECT EXISTS (SELECT 1 FROM documents WHERE knowledge_base_id = ? AND status <> ?)",
		kbID, model.DocumentStatusDeleted).Scan(&hasDocuments).Error; err != nil {
		return err
	}
	updates := map[string]any{
		"index_type": model.KnowledgeBaseIndexTypeFlat, "index_file_path": paths.Graph(kbID, 0),
		"vector_count": 0, "deleted_count": 0,
		"embedding_rebuild_status": model.KnowledgeBaseEmbeddingRebuildReady, "embedding_rebuild_error": "",
	}
	if hasDocuments {
		updates["embedding_rebuild_status"] = model.KnowledgeBaseEmbeddingRebuildRequired
		updates["embedding_rebuild_error"] = "Legacy vector database was missing"
	}
	if err := tx.Model(&model.KnowledgeBase{}).Where("id = ?", kbID).UpdateColumns(updates).Error; err != nil {
		return err
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(filepath.Join(dir, "files"), 0755); err != nil {
		return err
	}
	// Publish a complete SQLite file so a failed initialization cannot leave
	// an empty file at the location used by the existing-store migration.
	staged, err := os.CreateTemp(dir, ".vectors-*.db")
	if err != nil {
		return err
	}
	stagedPath := staged.Name()
	defer os.Remove(stagedPath)
	if err := staged.Close(); err != nil {
		return err
	}
	dsn, err := database.SQLiteFileURI(stagedPath, "mode=rw")
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return err
	}
	_, createErr := db.Exec(vectorTable5)
	if err := errors.Join(createErr, db.Close()); err != nil {
		return err
	}
	if err := os.Rename(stagedPath, path); err != nil {
		return err
	}
	if hasDocuments {
		applogger.Warn("Legacy KB vector database was missing and needs rebuilding", "kb_id", kbID)
	}
	return nil
}

func migrateKBVectors5(path string) error {
	dsn, err := database.SQLiteFileURI(path, "mode=rw")
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	var migrated bool
	if err := db.QueryRow("SELECT EXISTS (SELECT 1 FROM pragma_table_info('vectors') WHERE name='embedding_config_id')").Scan(&migrated); err != nil {
		return err
	}
	if migrated {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, query := range []string{
		"ALTER TABLE vectors RENAME TO vectors_legacy_5",
		vectorTable5,
		`INSERT INTO vectors (id, chunk_id, embedding, created_at)
			SELECT id, chunk_id, embedding, COALESCE(created_at,CURRENT_TIMESTAMP) FROM vectors_legacy_5`,
		"DROP TABLE vectors_legacy_5",
	} {
		if _, err := tx.Exec(query); err != nil {
			return err
		}
	}
	return tx.Commit()
}
