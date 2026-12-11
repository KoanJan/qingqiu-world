package handler

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"qingqiu-world-server/internal/service/embedding"
	"strings"

	"qingqiu-world-server/internal/config"
	"qingqiu-world-server/internal/constants"
	"qingqiu-world-server/internal/database"
	"qingqiu-world-server/internal/dops"
	applogger "qingqiu-world-server/internal/logger"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/schema"
	"qingqiu-world-server/internal/service/kb"
	"qingqiu-world-server/internal/service/kb/paths"

	"qingqiu-world-server/internal/api/response"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// CreateKnowledgeBase handles creating a new knowledge base.
func (h *Handler) CreateKnowledgeBase(c *gin.Context) {
	var req schema.KnowledgeBaseCreate
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, err.Error())
		return
	}

	entity := model.KnowledgeBase{
		Name:        req.Name,
		Description: req.Description,
	}

	if err := kb.CreateKnowledgeBase(&entity); err != nil {
		response.InternalError(c, err.Error())
		return
	}

	response.Success(c, entity)
}

// ListKnowledgeBases handles listing all knowledge bases.
func (h *Handler) ListKnowledgeBases(c *gin.Context) {
	skip, limit := getPagination(c)
	entities, err := dops.GetMulti[model.KnowledgeBase](skip, limit)
	if err != nil {
		response.InternalError(c, err.Error())
		return
	}

	type kbWithStats struct {
		model.KnowledgeBase
		DocumentCount int64 `json:"document_count"`
	}

	results := make([]kbWithStats, 0)
	for _, entity := range entities {
		count, err := dops.CountDocumentsInKB(entity.ID)
		if err != nil {
			applogger.Error("failed to count documents for KB list", "kb_id", entity.ID, "error", err)
		}
		results = append(results, kbWithStats{
			KnowledgeBase: entity,
			DocumentCount: count,
		})
	}

	response.Success(c, results)
}

// GetKnowledgeBase handles retrieving a single knowledge base by ID.
func (h *Handler) GetKnowledgeBase(c *gin.Context) {
	entity, err := dops.Get[model.KnowledgeBase](getPathID(c))
	if err != nil {
		response.NotFound(c, err.Error())
		return
	}
	response.Success(c, entity)
}

// UpdateKnowledgeBase handles updating an existing knowledge base.
func (h *Handler) UpdateKnowledgeBase(c *gin.Context) {
	var req schema.KnowledgeBaseUpdate
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, err.Error())
		return
	}

	if req.KeywordRatio != nil {
		if _, err := validateKeywordRatio(*req.KeywordRatio); err != nil {
			response.BadRequest(c, err.Error())
			return
		}
	}

	id := getPathID(c)
	entity, err := dops.Get[model.KnowledgeBase](id)
	if err != nil {
		response.NotFound(c, err.Error())
		return
	}

	updates := req.BuildUpdates()
	if len(updates) > 0 {
		if err := dops.Update(entity, updates); err != nil {
			response.InternalError(c, err.Error())
			return
		}
	}

	response.Success(c, entity)
}

// DeleteKnowledgeBase handles deleting a knowledge base and its resources.
func (h *Handler) DeleteKnowledgeBase(c *gin.Context) {
	id := getPathID(c)
	if err := kb.DeleteKnowledgeBase(id); err != nil {
		response.InternalError(c, err.Error())
		return
	}
	response.Success(c, nil)
}

// ListDocuments handles listing documents in a knowledge base.
func (h *Handler) ListDocuments(c *gin.Context) {
	kbID := getPathID(c)
	documents, err := dops.ListDocumentsInKB(kbID)
	if err != nil {
		response.InternalError(c, err.Error())
		return
	}
	response.Success(c, documents)
}

// UploadDocument handles uploading a document to a knowledge base.
func (h *Handler) UploadDocument(c *gin.Context) {
	kbID := getPathID(c)
	if _, err := dops.Get[model.KnowledgeBase](kbID); err != nil {
		response.NotFound(c, "Knowledge base not found")
		return
	}

	file, header, err := c.Request.FormFile("file")
	if err != nil {
		response.BadRequest(c, "No file provided")
		return
	}
	defer file.Close()

	// Validate file extension
	ext := strings.ToLower(filepath.Ext(header.Filename))
	if !constants.IsAllowedFileExtension(ext) {
		response.BadRequest(c, fmt.Sprintf("Unsupported file type: %s. Allowed types: .txt, .md, .pdf", ext))
		return
	}

	kbDir := config.Get().GetKBDir()
	docDir := filepath.Join(kbDir, fmt.Sprintf("%d", kbID), "files")
	if err := os.MkdirAll(docDir, 0755); err != nil {
		response.InternalError(c, err.Error())
		return
	}

	// The client filename is presentation metadata only. CreateTemp generates
	// an opaque server-side path, preventing traversal and same-name overwrite.
	dst, err := os.CreateTemp(docDir, "upload-*"+ext)
	if err != nil {
		applogger.Error("failed to create KB upload file", "kb_id", kbID, "error", err)
		response.InternalError(c, err.Error())
		return
	}
	filePath := dst.Name()

	if _, err := dst.ReadFrom(file); err != nil {
		_ = dst.Close()
		if removeErr := os.Remove(filePath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			applogger.Error("failed to remove incomplete KB upload", "kb_id", kbID, "path", filePath, "error", removeErr)
		}
		applogger.Error("failed to write KB upload", "kb_id", kbID, "error", err)
		response.InternalError(c, err.Error())
		return
	}
	if err := dst.Close(); err != nil {
		if removeErr := os.Remove(filePath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			applogger.Error("failed to remove unclosed KB upload", "kb_id", kbID, "path", filePath, "error", removeErr)
		}
		applogger.Error("failed to close KB upload", "kb_id", kbID, "error", err)
		response.InternalError(c, err.Error())
		return
	}

	doc := model.Document{
		KnowledgeBaseID: kbID,
		Title:           header.Filename,
		SourceKind:      model.DocumentSourceKindLocalUpload,
		SourceURI:       "upload://local",
		Source:          "local_upload",
		FilePath:        paths.Upload(kbID, filepath.Base(filePath)),
		FileSize:        header.Size,
		FileType:        ext,
		Status:          model.DocumentStatusPending,
	}
	if err := dops.Create(&doc); err != nil {
		if removeErr := os.Remove(filePath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			applogger.Error("failed to remove untracked KB upload", "kb_id", kbID, "path", filePath, "error", removeErr)
		}
		applogger.Error("failed to create KB document", "kb_id", kbID, "error", err)
		response.InternalError(c, err.Error())
		return
	}
	if err := kb.SubmitDocument(doc.ID); err != nil {
		applogger.Error("failed to queue KB document", "kb_id", kbID, "doc_id", doc.ID, "error", err)
		if updateErr := dops.Update(&doc, map[string]interface{}{
			"status":        model.DocumentStatusFailed,
			"error_message": err.Error(),
		}); updateErr != nil {
			applogger.Error("failed to mark unqueued KB document as failed", "kb_id", kbID, "doc_id", doc.ID, "error", updateErr)
		}
		response.InternalError(c, "Document uploaded but could not be queued for processing")
		return
	}

	response.Success(c, doc)
}

// GetDocument handles retrieving a single document by ID.
func (h *Handler) GetDocument(c *gin.Context) {
	kbID := getPathID(c)
	docID := getPathIDByParam(c, "doc_id")
	entity, err := dops.Get[model.Document](docID)
	if err != nil || entity.KnowledgeBaseID != kbID {
		response.NotFound(c, "Document not found in knowledge base")
		return
	}
	response.Success(c, entity)
}

// DeleteDocument handles deleting a document and its chunks.
func (h *Handler) DeleteDocument(c *gin.Context) {
	ctx, release, err := embedding.Begin(c.Request.Context())
	if err != nil {
		return
	}
	defer release()
	kbID := getPathID(c)
	docID := getPathIDByParam(c, "doc_id")
	doc, err := dops.Get[model.Document](docID)
	if err != nil || doc.KnowledgeBaseID != kbID {
		response.NotFound(c, "Document not found in knowledge base")
		return
	}

	if doc.FilePath != "" {
		path, err := kb.ResolveDocumentSource(*doc)
		if err == nil {
			err = os.Remove(path)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			applogger.Error("failed to remove document source file", "doc_id", docID, "path", doc.FilePath, "error", err)
			response.InternalError(c, "Failed to delete document source file")
			return
		}
	}

	if err := database.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		deleted := tx.Model(&model.DocumentChunk{}).Where("document_id=? AND deleted=0", docID).Update("deleted", 1)
		if deleted.Error != nil {
			return deleted.Error
		}
		if deleted.RowsAffected > 0 {
			if err := tx.Model(&model.KnowledgeBase{}).Where("id=?", kbID).Update("deleted_count", gorm.Expr("deleted_count + ?", deleted.RowsAffected)).Error; err != nil {
				return err
			}
		}
		if err := kb.RecordDocumentVectorChanges(tx, docID, 0); err != nil {
			return err
		}
		return tx.Delete(&model.Document{}, docID).Error
	}); err != nil {
		applogger.Error("Failed to delete document", "doc_id", docID, "error", err)
		response.InternalError(c, "Failed to delete document")
		return
	}
	if err := kb.MarkRelationsStaleForDocument(docID, "document deleted"); err != nil {
		applogger.Error("Failed to mark document relations stale", "doc_id", docID, "error", err)
	}

	response.Success(c, nil)
}

// ListKBAccess handles listing the agents granted access to a knowledge base.
func (h *Handler) ListKBAccess(c *gin.Context) {
	kbID := getPathID(c)
	persons, err := dops.ListGrantedPersons(kbID)
	if err != nil {
		applogger.Error("ListKBAccess: failed to list granted persons", "kb_id", kbID, "error", err)
		response.InternalError(c, err.Error())
		return
	}
	response.Success(c, schema.NewKBAccessPersonList(persons))
}

// GrantKBAccess handles granting an agent access to a knowledge base.
// The request body carries the target person_id.
func (h *Handler) GrantKBAccess(c *gin.Context) {
	kbID := getPathID(c)
	var req schema.KBAccessGrant
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, err.Error())
		return
	}

	if err := dops.GrantKBAccess(kbID, req.PersonID); err != nil {
		// Existence/type validation failures surface as gorm.ErrRecordNotFound
		// from the wrapped dops layer; they are client errors, the rest internal.
		if errors.Is(err, gorm.ErrRecordNotFound) {
			response.BadRequest(c, err.Error())
			return
		}
		applogger.Error("GrantKBAccess: failed to grant access", "kb_id", kbID, "person_id", req.PersonID, "error", err)
		response.InternalError(c, err.Error())
		return
	}
	response.SuccessMessage(c, "KB access granted", nil)
}

// RevokeKBAccess handles revoking an agent's access to a knowledge base.
// The agent to revoke is identified by the pid path parameter.
func (h *Handler) RevokeKBAccess(c *gin.Context) {
	kbID := getPathID(c)
	personID := getPathIDByParam(c, "pid")
	if err := dops.RevokeKBAccess(kbID, personID); err != nil {
		applogger.Error("RevokeKBAccess: failed to revoke access", "kb_id", kbID, "person_id", personID, "error", err)
		response.InternalError(c, err.Error())
		return
	}
	response.SuccessMessage(c, "KB access revoked", nil)
}

// isImageFile checks if the file extension indicates an image.
func isImageFile(filename string) bool {
	ext := strings.ToLower(filepath.Ext(filename))
	imageExts := []string{".jpg", ".jpeg", ".png", ".gif", ".webp", ".bmp"}
	for _, e := range imageExts {
		if ext == e {
			return true
		}
	}
	return false
}

// validateKeywordRatio checks that a hybrid-retrieval keyword weight is a
// usable ratio within [0, 1].
func validateKeywordRatio(v float64) (float64, error) {
	if math.IsNaN(v) || v < 0 || v > 1 {
		return 0, fmt.Errorf("keyword_ratio must be within [0, 1], got %v", v)
	}
	return v, nil
}
