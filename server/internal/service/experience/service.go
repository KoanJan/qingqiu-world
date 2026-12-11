package experience

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"

	"qingqiu-world-server/internal/database"
	applogger "qingqiu-world-server/internal/logger"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/notification"
	"qingqiu-world-server/internal/service/embedding"
	"qingqiu-world-server/internal/service/llm"

	"gorm.io/gorm"
)

// Package-level state for the experience system singleton.
var (
	embeddingSvc *llm.EmbeddingService
	// notificationPublisher is an output-only port. The experience singleton emits
	// after persistence but never depends on SSE delivery succeeding.
	notificationPublisher           notification.Publisher = notification.NopPublisher{}
	initOnce                        sync.Once
	ready                           atomic.Bool
	backgroundJobs                  sync.WaitGroup
	backgroundCtx, cancelBackground = context.WithCancel(context.Background())
)

// Shutdown cancels asynchronous ingestion and waits for ingestion and
// reflection. The application first stops HTTP handlers and Agent runtimes.
func Shutdown() {
	cancelBackground()
	backgroundJobs.Wait()
}

// Init sets the embedding service reference for the experience system.
// Must be called once during application startup, before any experience operations.
// Idempotent: only the first call has effect.
// embeddingSvc may be nil if no embedding service is configured. publisher is
// the already-wired application event projector; nil retains the safe no-op.
func Init(es *llm.EmbeddingService, publisher notification.Publisher) {
	initOnce.Do(func() {
		embeddingSvc = es
		if publisher != nil {
			notificationPublisher = publisher
		}
		ready.Store(true)
		applogger.Info("Experience system initialized")
	})
}

func embeddingAvailable() bool {
	return embedding.Available() || (!embedding.Managed() && embeddingSvc != nil)
}

func panicIfNotReady() {
	if !ready.Load() {
		panic("Experience system not initialized")
	}
}

// createExperience inserts a private experience and computes its embedding
// from the description. Called internally by CheckReflection and CheckLearning.
//
// sourceID identifies the origin resource, interpreted by source:
//   - source=1 (Reflection): sourceID = session_id
//   - source=2 (Learn):       sourceID = public_experience_id
func createExperience(ctx context.Context, personID int64, source model.AgentExperienceSource, sourceID int64, title, description, whenToUse, guidelines, pitfalls, procedure string) (*model.AgentExperience, error) {
	ctx, release, err := embedding.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	emb, err := embedding.EmbedSingle(ctx, description, embeddingSvc)
	if err != nil {
		return nil, fmt.Errorf("embed experience description: %w", err)
	}

	exp := &model.AgentExperience{
		PersonID:    personID,
		Title:       title,
		Description: description,
		WhenToUse:   whenToUse,
		Guidelines:  guidelines,
		Pitfalls:    pitfalls,
		Procedure:   procedure,
		Source:      source,
		SourceID:    sourceID,
	}

	if err := database.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(exp).Error; err != nil {
			return err
		}
		src := embedding.Source{Kind: model.EmbeddingAgentExperience, ID: exp.ID, Parts: []string{description}}
		if err := embedding.Save(ctx, tx, src, [][]float32{emb}); err != nil {
			return err
		}
		return embedding.RecordSourceChange(tx, src.Kind, src.ID, 0, false)
	}); err != nil {
		return nil, err
	}

	applogger.Info("AgentExperience created",
		"id", exp.ID,
		"person_id", personID,
		"source", source,
		"source_id", sourceID,
	)
	return exp, nil
}

// updateExperience overwrites an existing experience's content fields and
// re-embeds the description if it changed.
//
// source_id is intentionally NOT updated: it is a stable resource reference
// (session_id for reflection, public_experience_id for learn) that does not
// change when the content is refined. This replaces the previous
// source_fingerprint handling which needed source-type-specific branching.
//
// Called by the reflection step when the LLM determines that a newly distilled
// experience refines an existing one (update_exp_id > 0) rather than being a
// new lesson.
func updateExperience(ctx context.Context, expID, personID int64, title, description, whenToUse, guidelines, pitfalls, procedure string) error {
	ctx, release, err := embedding.Begin(ctx)
	if err != nil {
		return err
	}
	defer release()
	var exp model.AgentExperience
	if err := database.DB.Where("id = ? AND person_id = ?", expID, personID).First(&exp).Error; err != nil {
		return fmt.Errorf("experience not found: %w", err)
	}

	updates := map[string]interface{}{
		"title":       title,
		"description": description,
		"when_to_use": whenToUse,
		"guidelines":  guidelines,
		"pitfalls":    pitfalls,
		"procedure":   procedure,
	}

	var vector []float32
	if description != exp.Description {
		vector, err = embedding.EmbedSingle(ctx, description, embeddingSvc)
		if err != nil {
			return fmt.Errorf("re-embed experience description: %w", err)
		}
	}
	if err := database.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		update := tx.Model(&exp).Where("description=?", exp.Description).Updates(updates)
		if update.Error != nil {
			return update.Error
		}
		if update.RowsAffected != 1 {
			return fmt.Errorf("experience changed before update")
		}
		if vector == nil {
			return nil
		}
		src := embedding.Source{Kind: model.EmbeddingAgentExperience, ID: expID, Parts: []string{description}}
		if err := embedding.Save(ctx, tx, src, [][]float32{vector}); err != nil {
			return err
		}
		return embedding.RecordSourceChange(tx, src.Kind, src.ID, 0, false)
	}); err != nil {
		return err
	}

	applogger.Info("AgentExperience updated",
		"id", expID,
		"person_id", personID,
		"source", exp.Source,
		"description_changed", description != exp.Description,
	)
	return nil
}
