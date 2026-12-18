package embedding

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"

	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/vectorutils"

	"gorm.io/gorm"
)

type sourceRef struct {
	kind                                     model.EmbeddingSourceKind
	table, column, vectorTable, vectorColumn string
}

var sources = []sourceRef{
	{model.EmbeddingEvent, "events", "id", "event_vectors", "event_id"},
	{model.EmbeddingDailyMemory, "daily_memories", "id", "daily_memory_vectors", "daily_memory_id"},
	{model.EmbeddingCognitiveMemory, "cognitive_memories", "id", "cognitive_memory_vectors", "cognitive_memory_id"},
	{model.EmbeddingAgentExperience, "agent_experiences", "id", "agent_experience_vectors", "experience_id"},
	{model.EmbeddingPublicExperience, "public_experiences", "id", "public_experience_vectors", "experience_id"},
	{model.EmbeddingKBChunk, "document_chunks", "id", "", ""},
}

func specFor(kind model.EmbeddingSourceKind) sourceRef {
	// The source enum starts at one and follows this fixed list.
	return sources[int(kind)-1]
}

type Source struct {
	Kind                  model.EmbeddingSourceKind
	ID, KBID, VersionID   int64
	Parts                 []string
	missingEventReference *model.Event
}

func EventEligible(kind model.EventType) bool {
	switch kind {
	case model.EventTypeMessage, model.EventTypeJinshu, model.EventTypeWorkCompleted, model.EventTypePSDigest:
		return true
	default:
		return false
	}
}

func readEvent(db *gorm.DB, event model.Event) (string, error) {
	switch event.EventType {
	case model.EventTypeMessage:
		var row model.Message
		err := db.First(&row, event.RefID).Error
		return row.Content, err
	case model.EventTypeJinshu:
		var row model.Jinshu
		err := db.First(&row, event.RefID).Error
		return strings.TrimSpace(row.Topic + "\n" + row.Description), err
	case model.EventTypePSDigest:
		var row model.PSDigest
		err := db.First(&row, event.RefID).Error
		return row.Digest, err
	case model.EventTypeWorkCompleted:
		var row model.Work
		if err := db.First(&row, event.RefID).Error; err != nil {
			return "", err
		}
		var handoff model.FocusHandoff
		err := db.Where("work_id=? AND person_id=? AND created_at<=?", row.ID, row.PersonID, event.CreatedAt).
			Order("created_at DESC, id DESC").Take(&handoff).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return "", err
		}
		return fmt.Sprintf("%s\nStatus: %d\n%s", row.Description, row.Status, handoff.Summary), nil
	}
	return "", nil
}

// ReadSource returns current input without requiring any configuration or vector data.
func ReadSource(db *gorm.DB, kind model.EmbeddingSourceKind, id int64) (Source, error) {
	s := Source{Kind: kind, ID: id}
	var err error
	switch kind {
	case model.EmbeddingEvent:
		var row model.Event
		if err = db.First(&row, id).Error; err == nil && EventEligible(row.EventType) {
			var text string
			text, err = readEvent(db, row)
			if errors.Is(err, gorm.ErrRecordNotFound) {
				s.missingEventReference = &row
			}
			if err != nil {
				return s, err
			}
			s.Parts = []string{text}
		}
	case model.EmbeddingDailyMemory:
		var row model.DailyMemory
		if err = db.First(&row, id).Error; err == nil {
			s.Parts = []string{row.Summary}
		}
	case model.EmbeddingCognitiveMemory:
		var row model.CognitiveMemory
		if err = db.First(&row, id).Error; err == nil {
			s.Parts = []string{row.Description}
			var version model.CognitiveMemoryVersion
			find := db.Where("memory_id=?", id).Order("revision DESC").Take(&version).Error
			if find != nil && !errors.Is(find, gorm.ErrRecordNotFound) {
				return s, find
			}
			if find == nil {
				s.VersionID = version.ID
				if strings.TrimSpace(version.Impression) != "" {
					s.Parts = append(s.Parts, version.Impression)
				}
			}
		}
	case model.EmbeddingAgentExperience:
		var row model.AgentExperience
		if err = db.First(&row, id).Error; err == nil {
			s.Parts = []string{row.Description}
		}
	case model.EmbeddingPublicExperience:
		var row model.PublicExperience
		if err = db.First(&row, id).Error; err == nil && row.Status == model.PublicExperienceStatusActive {
			s.Parts = []string{row.Description}
		}
	case model.EmbeddingKBChunk:
		var row model.DocumentChunk
		err = db.Table("document_chunks AS c").Select("c.*").
			Joins("JOIN documents d ON d.id=c.document_id").
			Where("c.id=? AND c.deleted=0 AND d.status=? AND c.revision_id=d.active_revision_id", id, model.DocumentStatusReady).
			Take(&row).Error
		if err == nil {
			s.KBID = row.KnowledgeBaseID
			s.Parts = []string{row.SearchText}
		}
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return s, nil
	}
	return s, err
}

func Fingerprint(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text))) }

// FilterVectors scopes a vector query to the operation's immutable namespace.
func FilterVectors(ctx context.Context, db *gorm.DB, column string) *gorm.DB {
	return db.Where(column+" = ?", ConfigID(ctx))
}

// Save only writes the namespace bound to a business operation.
func Save(ctx context.Context, tx *gorm.DB, s Source, vectors [][]float32) error {
	return saveVectors(tx, ConfigID(ctx), s, vectors)
}

func saveVectors(tx *gorm.DB, configID int64, s Source, vectors [][]float32) error {
	spec := specFor(s.Kind)
	if len(vectors) == 0 {
		if err := tx.Exec("DELETE FROM "+spec.vectorTable+" WHERE embedding_config_id=? AND "+spec.vectorColumn+"=?", configID, s.ID).Error; err != nil {
			return err
		}
	} else {
		stamp := ""
		value := ""
		if s.Kind == model.EmbeddingEvent || s.Kind == model.EmbeddingAgentExperience || s.Kind == model.EmbeddingPublicExperience {
			stamp = ",created_at"
			value = ",CURRENT_TIMESTAMP"
		}
		q := "INSERT INTO " + spec.vectorTable + " (embedding_config_id," + spec.vectorColumn + ",source_fingerprint,embedding" + stamp + ") VALUES (?,?,?,?" + value + ") ON CONFLICT(embedding_config_id," + spec.vectorColumn + ") DO UPDATE SET source_fingerprint=excluded.source_fingerprint, embedding=excluded.embedding"
		if err := tx.Exec(q, configID, s.ID, Fingerprint(s.Parts[0]), vectorutils.Float32SliceToBlob(vectors[0])).Error; err != nil {
			return err
		}
	}
	if s.Kind != model.EmbeddingCognitiveMemory {
		return nil
	}
	if err := tx.Exec(`DELETE FROM cognitive_memory_version_vectors WHERE embedding_config_id=?
		AND cognitive_memory_version_id IN (SELECT id FROM cognitive_memory_versions WHERE memory_id=? AND id<>?)`, configID, s.ID, s.VersionID).Error; err != nil {
		return err
	}
	if len(vectors) < 2 {
		return nil
	}
	return tx.Exec(`INSERT INTO cognitive_memory_version_vectors (embedding_config_id,cognitive_memory_version_id,source_fingerprint,embedding)
		VALUES (?,?,?,?) ON CONFLICT (embedding_config_id,cognitive_memory_version_id) DO UPDATE SET
		source_fingerprint=excluded.source_fingerprint,embedding=excluded.embedding`,
		configID, s.VersionID, Fingerprint(s.Parts[1]), vectorutils.Float32SliceToBlob(vectors[1])).Error
}

// LoadVectors reads vectors by business ID from the operation's namespace.
func LoadVectors(ctx context.Context, db *gorm.DB, kind model.EmbeddingSourceKind, ids []int64) (map[int64][]byte, error) {
	spec := specFor(kind)
	return loadVectorRows(ctx, db, spec.vectorTable, spec.vectorColumn, ids)
}

func loadVectorRows(ctx context.Context, db *gorm.DB, table, column string, ids []int64) (map[int64][]byte, error) {
	result := make(map[int64][]byte, len(ids))
	for start := 0; start < len(ids); start += 200 {
		end := min(start+200, len(ids))
		var rows []struct {
			ID        int64
			Embedding []byte
		}
		if err := db.WithContext(ctx).Table(table).Select(column+" AS id, embedding").
			Where(column+" IN ? AND embedding_config_id=?", ids[start:end], ConfigID(ctx)).Scan(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			result[row.ID] = row.Embedding
		}
	}
	return result, nil
}

// CurrentImpressions reads only vectors belonging to the latest revision.
func CurrentImpressions(ctx context.Context, db *gorm.DB, ids []int64) (map[int64][]byte, error) {
	result := make(map[int64][]byte, len(ids))
	for start := 0; start < len(ids); start += 200 {
		var rows []struct {
			MemoryID  int64
			Embedding []byte
		}
		if err := db.WithContext(ctx).Table("cognitive_memory_versions v").Select("v.memory_id, vec.embedding").
			Joins("JOIN cognitive_memory_version_vectors vec ON vec.cognitive_memory_version_id=v.id AND vec.embedding_config_id=?", ConfigID(ctx)).
			Where("v.memory_id IN ? AND v.revision=(SELECT MAX(revision) FROM cognitive_memory_versions WHERE memory_id=v.memory_id)", ids[start:min(start+200, len(ids))]).
			Scan(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			result[row.MemoryID] = row.Embedding
		}
	}
	return result, nil
}

// SaveImpression updates only the new impression vector and retires older versions in this namespace.
func SaveImpression(ctx context.Context, tx *gorm.DB, memoryID, versionID int64, text string, vec []byte) error {
	configID := ConfigID(ctx)
	if err := tx.Exec(`DELETE FROM cognitive_memory_version_vectors WHERE embedding_config_id=? AND cognitive_memory_version_id IN
		(SELECT id FROM cognitive_memory_versions WHERE memory_id=? AND id<>?)`, configID, memoryID, versionID).Error; err != nil {
		return err
	}
	return tx.Exec(`INSERT INTO cognitive_memory_version_vectors (embedding_config_id,cognitive_memory_version_id,source_fingerprint,embedding)
		VALUES (?,?,?,?) ON CONFLICT (embedding_config_id,cognitive_memory_version_id) DO UPDATE SET
		source_fingerprint=excluded.source_fingerprint,embedding=excluded.embedding`, configID, versionID, Fingerprint(text), vec).Error
}

// reusableMainVectors leaves missing parts nil so the worker can batch them
// across sources. An updated impression can reuse its unchanged description.
func reusableMainVectors(db *gorm.DB, config model.EmbeddingConfig, s Source) ([][]float32, error) {
	spec := specFor(s.Kind)
	vectors := make([][]float32, len(s.Parts))
	for i, text := range s.Parts {
		table, column, id := spec.vectorTable, spec.vectorColumn, s.ID
		if i == 1 && s.Kind == model.EmbeddingCognitiveMemory {
			table, column, id = "cognitive_memory_version_vectors", "cognitive_memory_version_id", s.VersionID
		}
		var row struct{ Embedding []byte }
		err := db.Table(table).Select("embedding").
			Where(column+"=? AND embedding_config_id=? AND source_fingerprint=?", id, config.ID, Fingerprint(text)).Take(&row).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		if err == nil && len(row.Embedding) == config.EmbeddingDimension*4 {
			vectors[i] = vectorutils.BlobToFloat32Slice(row.Embedding)
		}
	}
	return vectors, nil
}
