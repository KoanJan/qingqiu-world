package memory

import (
	"context"
	"sync"
	"sync/atomic"

	"qingqiu-world-server/internal/database"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/embedding"
	"qingqiu-world-server/internal/service/llm"
	"qingqiu-world-server/internal/service/vectorutils"

	applogger "qingqiu-world-server/internal/logger"
)

// Package-level state for the memory system singleton.
var (
	embeddingSvc *llm.EmbeddingService
	initOnce     sync.Once
	ready        atomic.Bool
)

// Init sets the embedding service reference for the memory system.
// Must be called once during application startup, before any memory operations.
// Idempotent: only the first call has effect.
// An initial installation may not have an embedding service. Source memory,
// lexical recall, and observation maintenance remain available in that case;
// vector-dependent background work starts after a configured restart.
func Init(es *llm.EmbeddingService) {
	initOnce.Do(func() {
		embeddingSvc = es
		ready.Store(true)
		applogger.Info("Memory system initialized")
	})
}

// EmbeddingAvailable reports whether this process has a configured embedding
// service. The service is fixed at startup, so concurrent reads are safe.
func EmbeddingAvailable() bool {
	return embedding.Available() || (!embedding.Managed() && embeddingSvc != nil)
}

func panicIfNotReady() {
	if !ready.Load() {
		panic("Memory system not initialized")
	}
}

// Run runs background memory jobs and waits for them on cancellation.
// Init must be called first.
func Run(ctx context.Context) {
	panicIfNotReady()
	var jobs sync.WaitGroup
	jobs.Go(func() { startEventVectorization(ctx) })
	jobs.Go(func() { startTermIndexMaintenance(ctx) })
	jobs.Go(func() { runDailyCron(ctx) })
	jobs.Go(func() { runDailyMemoryIndex(ctx) })
	if !embedding.Managed() && EmbeddingAvailable() {
		jobs.Go(func() { runVectorBackfill(ctx) })
	}
	applogger.Info("Memory background services started")
	jobs.Wait()
}

// OnRetrievalHit applies chat-history retrieval hits to the corresponding
// observations. Init must be called first.
func OnRetrievalHit(personID int64, messageIDs []int64) {
	panicIfNotReady()
	applyRetrievalHits(personID, messageIDs)
}

// CheckProfileDensity checks whether enough observations exist to refresh an
// entity profile. Init must be called first.
func CheckProfileDensity(ctx context.Context, personID int64) int {
	panicIfNotReady()
	return checkDensity(ctx, personID)
}

// applyRetrievalHits applies a retrieval hit to observations associated with the given
// chat-history message IDs. Called when context engineering retrieval
// fetches historical segments for the LLM prompt — these segments
// represent prior events the agent's memory system should recognise as
// having been recalled.
func applyRetrievalHits(personID int64, messageIDs []int64) {
	if len(messageIDs) == 0 {
		return
	}

	// Find events for these messages (event_type=1 = EventTypeMessage)
	var events []model.Event
	if err := database.DB.Where("event_type = ? AND ref_id IN ?", model.EventTypeMessage, messageIDs).
		Find(&events).Error; err != nil {
		applogger.Error("processRetrievalHit: failed to load events", "error", err)
		return
	}

	if len(events) == 0 {
		return
	}

	eventIDs := make([]int64, len(events))
	for i, e := range events {
		eventIDs[i] = e.ID
	}

	// Load observations for this agent that correspond to these events
	var observations []model.AgentObservation
	if err := database.DB.Where("person_id = ? AND event_id IN ?", personID, eventIDs).
		Find(&observations).Error; err != nil {
		applogger.Error("processRetrievalHit: failed to load observations", "error", err)
		return
	}

	hitCount := 0
	for i := range observations {
		obs := &observations[i]
		delta := onRetrievalHit(obs)
		if delta > 0 {
			hitCount++
		}

		// Persist the updated scores
		if err := database.DB.Model(&model.AgentObservation{}).Where("id = ?", obs.ID).Updates(map[string]interface{}{
			"importance":       obs.Importance,
			"last_accessed_at": obs.LastAccessedAt,
			"last_scored_at":   obs.LastScoredAt,
		}).Error; err != nil {
			applogger.Error("processRetrievalHit: failed to persist observation scores", "obs_id", obs.ID, "error", err)
		}

		// Propagate relevance (time-adjacent, similar, same-session)
		// for hits that moved the importance needle.
		if delta > 0 {
			go propagateRetrievalHit(obs, delta)
		}
	}

	if hitCount > 0 {
		applogger.Info("Retrieval hit applied to memory observations",
			"person_id", personID,
			"message_ids", len(messageIDs),
			"observation_count", len(observations),
			"hit_count", hitCount,
		)
	}
}

// propagateRetrievalHit runs relevance propagation for a retrieval-hit observation.
// Uses a best-effort approach: loads observations from the same session and
// applies temporal adjacency propagation.
func propagateRetrievalHit(obs *model.AgentObservation, delta float64) {
	ctx, release, err := embedding.Begin(context.Background())
	if err != nil {
		return
	}
	defer release()
	sessionID := getEventSessionID(obs.EventID)
	if sessionID == 0 {
		return
	}

	var sessionObservations []model.AgentObservation
	if err := database.DB.Where("person_id = ? AND event_id IN (SELECT id FROM events WHERE event_type = ? AND ref_id IN (SELECT id FROM messages WHERE session_id = ?))",
		obs.PersonID, model.EventTypeMessage, sessionID).
		Find(&sessionObservations).Error; err != nil {
		applogger.Error("propagateRetrievalHit: failed to load session observations", "person_id", obs.PersonID, "session_id", sessionID, "error", err)
		return
	}

	// Build the context slice needed by PropagateRelevance
	obsWithCtx := make([]observationWithContext, len(sessionObservations))
	for i, o := range sessionObservations {
		obsWithCtx[i] = observationWithContext{
			ObservationID: o.ID,
			EventID:       o.EventID,
			SessionID:     sessionID,
		}
	}

	// Load the hit event's embedding for semantic propagation
	var hitEmbedding []float32
	var ev model.EventVector
	if err := embedding.FilterVectors(ctx, database.DB, "embedding_config_id").Where("event_id = ?", obs.EventID).First(&ev).Error; err != nil {
		applogger.Error("propagateRetrievalHit: failed to load event vector, semantic propagation will be skipped",
			"event_id", obs.EventID, "error", err)
	} else {
		hitEmbedding = vectorutils.BlobToFloat32Slice(ev.Embedding)
	}

	params := propagateParams{
		ctx:               ctx,
		DeltaBase:         delta,
		HitEventID:        obs.EventID,
		HitSessionID:      sessionID,
		HitEmbedding:      hitEmbedding,
		AllObservationIDs: obsWithCtx,
	}

	propagateRelevance(params)
}

// getEventSessionID returns the session_id for an event.
// For message events this comes from the messages table; for work-completion
// events it comes from the works table. Other event types have no session.
func getEventSessionID(eventID int64) int64 {
	var event model.Event
	if err := database.DB.First(&event, eventID).Error; err != nil {
		return 0
	}

	if event.EventType == model.EventTypeMessage {
		var msg model.Message
		if err := database.DB.First(&msg, event.RefID).Error; err != nil {
			return 0
		}
		return msg.SessionID
	}

	if event.EventType == model.EventTypeWorkCompleted {
		var work model.Work
		if err := database.DB.First(&work, event.RefID).Error; err != nil {
			return 0
		}
		return work.SessionID
	}

	return 0
}
