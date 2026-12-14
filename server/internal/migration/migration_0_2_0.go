package migration

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"qingqiu-world-server/internal/config"
	"qingqiu-world-server/internal/database"
	applogger "qingqiu-world-server/internal/logger"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/eventqueue"
	"qingqiu-world-server/internal/service/kb/paths"
)

func migrate_0_2_0(tx *gorm.DB) {
	if err := convert_0_2_0(tx); err != nil {
		panic(err)
	}
}

func convert_0_2_0(tx *gorm.DB) error {
	for _, step := range []string{"1.sql", "2.sql"} {
		if err := applyReleaseSQLFile(tx, "sql/0.2.0/"+step); err != nil {
			return err
		}
	}
	// SQLite datetime columns can hold offsets. Reformat in Go without losing
	// the instant or its subsecond precision.
	var alarms []struct {
		ID        int64
		TriggerAt time.Time
	}
	if err := tx.Table("scheduled_events").Select("id", "trigger_at").Scan(&alarms).Error; err != nil {
		return fmt.Errorf("normalize alarm times: %w", err)
	}
	for _, alarm := range alarms {
		if err := tx.Exec("UPDATE scheduled_events SET trigger_at = ? WHERE id = ?", alarm.TriggerAt.UTC(), alarm.ID).Error; err != nil {
			return fmt.Errorf("normalize alarm time: %w", err)
		}
	}
	if files := filesForRelease(tx); files != nil {
		if err := files.install(); err != nil {
			return fmt.Errorf("install file directories: %w", err)
		}
	}
	if err := discardZeroDeliveries_0_2_0(tx); err != nil {
		return fmt.Errorf("drop zero Event deliveries: %w", err)
	}
	if err := deduplicateDeliveries_0_2_0(tx); err != nil {
		return fmt.Errorf("deduplicate deliveries: %w", err)
	}
	if err := convertAlarms_0_2_0(tx); err != nil {
		return fmt.Errorf("convert alarms: %w", err)
	}
	if err := convertEmbedding_0_2_0(tx, config.Get().DataRoot); err != nil {
		return fmt.Errorf("convert embedding storage: %w", err)
	}
	if err := backfillEmbeddingNames_0_2_0(tx); err != nil {
		return fmt.Errorf("backfill embedding names: %w", err)
	}
	if err := convertKBLocations_0_2_0(tx, filesForRelease(tx)); err != nil {
		return fmt.Errorf("convert KB locations: %w", err)
	}
	return applyReleaseSQLFile(tx, "sql/0.2.0/8.sql")
}

func discardZeroDeliveries_0_2_0(tx *gorm.DB) error {
	// Update exactly the people whose queues contain only rows about to be removed.
	if err := tx.Exec(`UPDATE agent_states SET sleep_since = '' WHERE person_id IN (
  SELECT person_id FROM agent_event_buffers GROUP BY person_id
  HAVING SUM(CASE WHEN event_id != 0 THEN 1 ELSE 0 END) = 0
 )`).Error; err != nil {
		return err
	}
	result := tx.Exec("DELETE FROM agent_event_buffers WHERE event_id = 0")
	if result.Error == nil {
		applogger.Info("Removed historical deliveries without an Event", "count", result.RowsAffected)
	}
	return result.Error
}

// deduplicateDeliveries_0_2_0 consolidates equivalent historical delivery copies before enforcing
// uniqueness. The caller's transaction rolls back all changes on a conflict;
// a retry is safe and never invents deliveries for historical Events.
func deduplicateDeliveries_0_2_0(tx *gorm.DB) error {
	var groups []struct {
		PersonID int64
		EventID  int64
	}
	if err := tx.Model(&model.AgentEventBuffer{}).Select("person_id, event_id").Group("person_id, event_id").Having("COUNT(*) > 1").Scan(&groups).Error; err != nil {
		return err
	}
	for _, group := range groups {
		var rows []model.AgentEventBuffer
		if err := tx.Where("person_id = ? AND event_id = ?", group.PersonID, group.EventID).Order("id").Find(&rows).Error; err != nil {
			return err
		}
		retained, err := eventqueue.Deserialize(rows[0])
		if err != nil {
			return fmt.Errorf("decode duplicate buffer %d: %w", rows[0].ID, err)
		}
		for _, row := range rows[1:] {
			other, err := eventqueue.Deserialize(row)
			if err != nil {
				return fmt.Errorf("decode duplicate buffer %d: %w", row.ID, err)
			}
			if retained.Type != other.Type || (retained.Type != eventqueue.EventTypeAlarm &&
				(retained.SessionID != other.SessionID || !reflect.DeepEqual(retained.Payload, other.Payload))) {
				return fmt.Errorf("conflicting deliveries for person %d event %d", group.PersonID, group.EventID)
			}
			if retained.TriggerAction == nil {
				retained.TriggerAction = other.TriggerAction
			}
			if other.TriggerAction != nil && !reflect.DeepEqual(retained.TriggerAction, other.TriggerAction) {
				return fmt.Errorf("conflicting delivery provenance for person %d event %d", group.PersonID, group.EventID)
			}
		}
		encoded, err := eventqueue.Serialize(retained)
		if err != nil {
			return err
		}
		if err := tx.Model(&model.AgentEventBuffer{}).Where("id = ?", rows[0].ID).Update("payload_json", encoded).Error; err != nil {
			return err
		}
		if err := tx.Where("person_id = ? AND event_id = ? AND id != ?", group.PersonID, group.EventID, rows[0].ID).Delete(&model.AgentEventBuffer{}).Error; err != nil {
			return err
		}
	}
	// The released index has the same name but was not unique.
	if err := tx.Exec("DROP INDEX IF EXISTS idx_agent_event_buffer_person_event").Error; err != nil {
		return err
	}
	if err := tx.Exec("CREATE UNIQUE INDEX idx_agent_event_buffer_person_event ON agent_event_buffers(person_id, event_id)").Error; err != nil {
		return err
	}
	return tx.Exec("CREATE INDEX IF NOT EXISTS idx_agent_event_buffer_person_id ON agent_event_buffers(person_id, id)").Error
}

// convertAlarms_0_2_0 converts reminder storage and pending payloads before consumers start.
// It runs in the migration transaction; a failed conversion rolls back entirely.
func convertAlarms_0_2_0(tx *gorm.DB) error {
	if err := applyReleaseSQLFile(tx, "sql/0.2.0/4.sql"); err != nil {
		return err
	}
	if err := tx.Exec(`INSERT INTO alarms (id,person_id,trigger_at,reminder,status,created_at,updated_at)
 SELECT id,person_id,trigger_at,message,status,created_at,updated_at FROM scheduled_events`).Error; err != nil {
		return err
	}
	var pending []model.AgentEventBuffer
	if err := tx.Where("event_type = ?", eventqueue.EventTypeAlarm).Find(&pending).Error; err != nil {
		return err
	}
	for _, row := range pending {
		queued, err := eventqueue.Deserialize(row)
		if err != nil {
			return fmt.Errorf("alarm delivery %d payload: %w", row.ID, err)
		}
		var event model.Event
		if err := tx.Where("id = ? AND event_type = ?", row.EventID, model.EventTypeAlarm).Take(&event).Error; err != nil {
			return fmt.Errorf("alarm delivery %d source: %w", row.ID, err)
		}
		var alarm model.Alarm
		if err := tx.Where("id = ? AND person_id = ?", event.RefID, row.PersonID).Take(&alarm).Error; err != nil {
			return fmt.Errorf("alarm delivery %d owner: %w", row.ID, err)
		}
		payload := &eventqueue.AlarmPayload{AlarmID: alarm.ID, Reminder: alarm.Reminder, TriggerAt: alarm.TriggerAt, FiredAt: event.CreatedAt}
		queued.SessionID = 0
		queued.Payload = payload
		encoded, err := eventqueue.Serialize(queued)
		if err != nil {
			return err
		}
		if err := tx.Model(&model.AgentEventBuffer{}).Where("id = ?", row.ID).Updates(map[string]any{"session_id": 0, "payload_json": encoded}).Error; err != nil {
			return err
		}
	}
	return tx.Exec("DROP TABLE scheduled_events").Error
}

// convertEmbedding_0_2_0 isolates historical vectors with configuration zero. Activation of a
// verified configuration rebuilds them from their authoritative sources.
func convertEmbedding_0_2_0(tx *gorm.DB, dataRoot string) error {
	if err := discardOrphanEventVectors_0_2_0(tx); err != nil {
		return fmt.Errorf("discard orphan event vectors: %w", err)
	}
	if err := applyReleaseSQLFile(tx, "sql/0.2.0/5.sql"); err != nil {
		return err
	}
	var legacy struct {
		ID      int64
		ModelID string
		APIKey  string
	}
	if err := tx.Table("embedding_configs").Select("id, model_id, api_key").Order("id").Limit(1).Scan(&legacy).Error; err != nil {
		return err
	}
	legacyID := int64(0)
	if legacy.ID != 0 && strings.TrimSpace(legacy.ModelID) != "" && strings.TrimSpace(legacy.APIKey) != "" {
		legacyID = legacy.ID
		if err := tx.Exec("UPDATE embedding_configs SET frozen = true WHERE id = ?", legacyID).Error; err != nil {
			return err
		}
	}
	if err := tx.Exec("INSERT INTO embedding_settings (id, active_config_id, legacy_config_id, active_switch_task_id) VALUES (1, 0, ?, 0)", legacyID).Error; err != nil {
		return err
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
	if legacyID != 0 {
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
			if err := restoreMissingKBVectors_0_2_0(tx, id, path); err != nil {
				return fmt.Errorf("initialize missing knowledge base %d vector database: %w", id, err)
			}
			continue
		} else if err != nil {
			return fmt.Errorf("inspect knowledge base %d vector database: %w", id, err)
		}
		if err := migrateKBVectors_0_2_0(path); err != nil {
			return fmt.Errorf("migrate knowledge base %d vectors: %w", id, err)
		}
	}
	return nil
}

// The 0.1.21 vector writers used four types of referenced events. Keep the
// events themselves because they can still identify observations and decisions.
func discardOrphanEventVectors_0_2_0(tx *gorm.DB) error {
	result := tx.Exec(`DELETE FROM event_vectors AS v
 WHERE NOT EXISTS (SELECT 1 FROM events AS e WHERE e.id = v.event_id)
    OR EXISTS (
     SELECT 1 FROM events AS e
     WHERE e.id = v.event_id AND e.ref_id > 0 AND CASE e.event_type
      WHEN ? THEN NOT EXISTS (SELECT 1 FROM messages WHERE id = e.ref_id)
      WHEN ? THEN NOT EXISTS (SELECT 1 FROM jinshus WHERE id = e.ref_id)
      WHEN ? THEN NOT EXISTS (SELECT 1 FROM works WHERE id = e.ref_id)
      WHEN ? THEN NOT EXISTS (SELECT 1 FROM ps_digests WHERE id = e.ref_id)
      ELSE 0
     END
    )`, model.EventTypeMessage, model.EventTypeJinshu, model.EventTypeWorkCompleted, model.EventTypePSDigest)
	if result.Error != nil {
		return result.Error
	}
	applogger.Info("Removed historical event vectors without a source", "count", result.RowsAffected)
	return nil
}

const vectorTable_0_2_0 = `CREATE TABLE vectors (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	chunk_id INTEGER NOT NULL,
	embedding_config_id INTEGER NOT NULL DEFAULT 0,
	source_fingerprint TEXT NOT NULL DEFAULT '',
	embedding BLOB NOT NULL,
	created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
	UNIQUE (embedding_config_id, chunk_id)
)`

// restoreMissingKBVectors_0_2_0 repairs the store inside the migration-owned data copy.
func restoreMissingKBVectors_0_2_0(tx *gorm.DB, kbID int64, path string) error {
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
	_, createErr := db.Exec(vectorTable_0_2_0)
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

func migrateKBVectors_0_2_0(path string) error {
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
		vectorTable_0_2_0,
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

// backfillEmbeddingNames_0_2_0 backfills names on configurations that predate required names.
func backfillEmbeddingNames_0_2_0(tx *gorm.DB) error {
	var configs []model.EmbeddingConfig
	if err := tx.Select("id", "name", "model_id").Find(&configs).Error; err != nil {
		return err
	}
	for _, config := range configs {
		// Match save validation, including Unicode whitespace. An incomplete
		// legacy configuration without a model ID can still be filled in later.
		if strings.TrimSpace(config.Name) != "" || strings.TrimSpace(config.ModelID) == "" {
			continue
		}
		if err := tx.Model(&config).UpdateColumn("name", config.ModelID).Error; err != nil {
			return fmt.Errorf("backfill embedding configuration %d name: %w", config.ID, err)
		}
	}
	return nil
}

// convertKBLocations_0_2_0 removes the old root prefix from KB-owned file locations. The
// staged copy may already have moved, so resolve ownership from the stored
// layout and IDs without opening files through an old root. Upgrades use the
// same OS as the legacy data, so only native path separators are converted.
func convertKBLocations_0_2_0(tx *gorm.DB, files *ReleaseFiles) error {
	var documents []model.Document
	if err := tx.Select("id", "knowledge_base_id", "file_path").Where("file_path <> ''").Find(&documents).Error; err != nil {
		return err
	}
	for _, doc := range documents {
		location, err := migrateUploadLocation_0_2_0(doc.FilePath, &doc.KnowledgeBaseID)
		if err != nil {
			return fmt.Errorf("document %d upload location: %w", doc.ID, err)
		}
		if files != nil {
			files.rememberUpload("documents", "file_path", doc.ID, location)
		}
		if doc.FilePath != location {
			if err := tx.Model(&doc).UpdateColumn("file_path", location).Error; err != nil {
				return err
			}
		}
	}

	var revisions []struct {
		ID        int64
		BlobPath  string
		OwnerKBID *int64
	}
	if err := tx.Table("document_revisions AS r").Select("r.id, r.blob_path, d.knowledge_base_id AS owner_kb_id").
		Joins("LEFT JOIN documents AS d ON d.id = r.document_id").Where("r.blob_path <> ''").Scan(&revisions).Error; err != nil {
		return err
	}
	for _, revision := range revisions {
		// Deleted documents can leave immutable revisions behind. Their old
		// location still carries the KB identity even without a live owner row.
		location, err := migrateUploadLocation_0_2_0(revision.BlobPath, revision.OwnerKBID)
		if err != nil {
			return fmt.Errorf("document revision %d upload location: %w", revision.ID, err)
		}
		if files != nil {
			files.rememberUpload("document_revisions", "blob_path", revision.ID, location)
		}
		if revision.BlobPath != location {
			if err := tx.Model(&model.DocumentRevision{ID: revision.ID}).UpdateColumn("blob_path", location).Error; err != nil {
				return err
			}
		}
	}

	var books []model.KnowledgeBase
	if err := tx.Select("id", "index_file_path").Where("index_file_path <> ''").Find(&books).Error; err != nil {
		return err
	}
	for _, book := range books {
		location, err := migrateGraphLocation_0_2_0(book)
		if err != nil {
			return fmt.Errorf("knowledge base %d graph location: %w", book.ID, err)
		}
		if book.IndexFilePath != location {
			if err := tx.Model(&book).UpdateColumn("index_file_path", location).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

func migrateUploadLocation_0_2_0(old string, ownerKBID *int64) (string, error) {
	segments := strings.Split(filepath.ToSlash(old), "/")
	if len(segments) < 4 {
		return "", fmt.Errorf("expected kb/<id>/files/<filename>")
	}
	parts := segments[len(segments)-4:]
	kbID, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || (ownerKBID != nil && kbID != *ownerKBID) {
		return "", fmt.Errorf("upload location does not identify its knowledge base")
	}
	location := strings.Join(parts, "/")
	if _, err := paths.ResolveUpload("", kbID, location); err != nil {
		return "", err
	}
	return location, nil
}

func migrateGraphLocation_0_2_0(book model.KnowledgeBase) (string, error) {
	segments := strings.Split(filepath.ToSlash(book.IndexFilePath), "/")
	if len(segments) < 3 {
		return "", fmt.Errorf("expected kb/<id>/index file")
	}
	parts := segments[len(segments)-3:]
	var configID int64
	if name := parts[2]; name != "index.bin" {
		value, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(name, "index."), ".bin"), 10, 64)
		if err != nil || value <= 0 {
			return "", fmt.Errorf("invalid graph configuration ID")
		}
		configID = value
	}
	location := paths.Graph(book.ID, configID)
	if strings.Join(parts, "/") != location {
		return "", fmt.Errorf("graph location does not identify its knowledge base and configuration")
	}
	return location, nil
}
