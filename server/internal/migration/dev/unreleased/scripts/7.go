package scripts

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/kb/paths"

	"gorm.io/gorm"
)

// Convert7 removes the old root prefix from KB-owned file locations. The
// staged copy may already have moved, so resolve ownership from the stored
// layout and IDs without opening files through an old root. Upgrades use the
// same OS as the legacy data, so only native path separators are converted.
func Convert7(tx *gorm.DB, _ string) error {
	var documents []model.Document
	if err := tx.Select("id", "knowledge_base_id", "file_path").Where("file_path <> ''").Find(&documents).Error; err != nil {
		return err
	}
	for _, doc := range documents {
		location, err := migrateUploadLocation7(doc.FilePath, &doc.KnowledgeBaseID)
		if err != nil {
			return fmt.Errorf("document %d upload location: %w", doc.ID, err)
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
		location, err := migrateUploadLocation7(revision.BlobPath, revision.OwnerKBID)
		if err != nil {
			return fmt.Errorf("document revision %d upload location: %w", revision.ID, err)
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
		location, err := migrateGraphLocation7(book)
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

func migrateUploadLocation7(old string, ownerKBID *int64) (string, error) {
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

func migrateGraphLocation7(book model.KnowledgeBase) (string, error) {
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
