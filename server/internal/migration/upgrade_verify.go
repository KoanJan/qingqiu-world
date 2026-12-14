package migration

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"

	"gorm.io/gorm"
	"qingqiu-world-server/internal/config"
	"qingqiu-world-server/internal/database"
)

type kbUpgradeReference struct {
	table, column string
	id            int64
	location      string
}

func (f *ReleaseFiles) rememberUpload(table, column string, id int64, location string) {
	if err := verifyUpload(f.root, location); err == nil {
		f.kbUploads = append(f.kbUploads, kbUpgradeReference{table, column, id, location})
	}
}

func verifyUpload(root, location string) error {
	path := filepath.Join(root, filepath.FromSlash(location))
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("not a regular upload: %s", path)
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	return file.Close()
}

func (f *ReleaseFiles) CleanStage() error {
	return removeUpgradeDirectory(filepath.Join(f.root, upgradeStageName))
}

// ValidateReleaseResult runs before publishing completion or starting services.
func ValidateReleaseResult(db *gorm.DB, files *ReleaseFiles) error {
	var version string
	if err := db.Raw("SELECT version FROM db_versions ORDER BY id DESC LIMIT 1").Scan(&version).Error; err != nil {
		return err
	}
	if version != config.AppVersion {
		return fmt.Errorf("unexpected target database version %q", version)
	}
	for _, table := range []string{"alarms", "agent_event_buffers", "embedding_configs", "embedding_settings", "embedding_switch_tasks", "embedding_rebuild_items", "embedding_rebuild_scans", "event_vectors", "daily_memory_vectors", "cognitive_memory_vectors", "cognitive_memory_version_vectors", "documents", "document_revisions", "knowledge_bases"} {
		if !db.Migrator().HasTable(table) {
			return fmt.Errorf("expected release table %s", table)
		}
	}
	var integrity string
	if err := db.Raw("PRAGMA quick_check").Scan(&integrity).Error; err != nil {
		return err
	}
	if integrity != "ok" {
		return fmt.Errorf("main database integrity check: %s", integrity)
	}
	for name, expected := range files.installFingerprints {
		actual, err := fingerprintPaths(files.root, []string{name})
		if err != nil {
			return err
		}
		if actual != expected {
			return fmt.Errorf("migrated directory failed verification: %s", filepath.Join(files.root, name))
		}
	}
	for _, ref := range files.kbUploads {
		var location string
		if err := db.Table(ref.table).Select(ref.column).Where("id = ?", ref.id).Scan(&location).Error; err != nil {
			return err
		}
		if location != ref.location {
			return fmt.Errorf("migrated %s %d lost its upload reference", ref.table, ref.id)
		}
		if err := verifyUpload(files.root, location); err != nil {
			return fmt.Errorf("verify migrated upload %s: %w", location, err)
		}
	}
	var ids []int64
	if err := db.Table("knowledge_bases").Pluck("id", &ids).Error; err != nil {
		return err
	}
	for _, id := range ids {
		path := filepath.Join(files.root, "kb", fmt.Sprint(id), "vectors.db")
		if err := verifyVectors(path); err != nil {
			return fmt.Errorf("verify knowledge base %d vector database: %w", id, err)
		}
	}
	return nil
}

func verifyVectors(path string) error {
	uri, err := database.SQLiteFileURI(path, "mode=ro")
	if err != nil {
		return err
	}
	vectors, err := sql.Open("sqlite", uri)
	if err != nil {
		return err
	}
	defer vectors.Close()
	var fields int
	if err := vectors.QueryRow("SELECT COUNT(*) FROM pragma_table_info('vectors') WHERE name IN ('chunk_id', 'embedding_config_id', 'source_fingerprint', 'embedding')").Scan(&fields); err != nil {
		return err
	}
	if fields != 4 {
		return fmt.Errorf("unexpected vector database structure: %s", path)
	}
	return nil
}
