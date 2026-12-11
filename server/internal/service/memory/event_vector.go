package memory

import (
	"context"
	"time"

	"qingqiu-world-server/internal/model"

	applogger "qingqiu-world-server/internal/logger"
)

// embeddingJob carries the data needed for async embedding generation.
// The event record is already persisted by its producer;
// the background goroutine only needs eventID + content to call the
// embedding API and store the resulting vector.
type embeddingJob struct {
	eventID int64
	content string
}

const vectorizationChannelSize = 256
const vectorizerDrainTimeout = 3 * time.Second

// vectorizerCh is the buffered channel for async embedding generation.
// It is purely a vectorization work queue — no event creation, no
// observation creation. Those are handled by Event producers and
// CreateObservation (caller-side) respectively.
var vectorizerCh = make(chan embeddingJob, vectorizationChannelSize)

// ---------------------------------------------------------------------------
// External API — production
// ---------------------------------------------------------------------------

// RecordMessageEvent creates a memory event record for a message and enqueues
// async embedding generation. This is the production-side entry point.
//
// Sync: inserts the event row (fast local DB write) and returns eventID.
// Async: if embeddingSvc is configured, enqueues embedding generation to
// vectorizerCh. The background goroutine generates and stores the vector.
//
// This function does NOT create observations — that is the consumer's job.
// Agent runtimes call CreateObservation after receiving the event from
// eventqueue.
func RecordMessageEvent(messageID int64, content string) (int64, error) {
	eventID, err := createEvent(model.EventTypeMessage, messageID)
	if err != nil {
		return 0, err
	}

	EnqueueEventEmbedding(eventID, content)
	return eventID, nil
}

// EnqueueEventEmbedding schedules vectorization after a caller-owned Event
// transaction has committed. Event persistence never depends on this queue.
func EnqueueEventEmbedding(eventID int64, content string) {
	if EmbeddingAvailable() {
		select {
		case vectorizerCh <- embeddingJob{eventID: eventID, content: content}:
		default:
			applogger.Error("Embedding queue full, embedding generation skipped",
				"event_id", eventID)
		}
	}

}

// RecordBiographyEvent creates a memory event record for an agent's origin
// record. Unlike RecordMessageEvent, it does not enqueue embedding generation — an
// origin statement is a fixed self-orienting fact, not conversational content
// that needs semantic retrieval.
//
// The event type is EventTypeBiography and ref_id points to the
// AgentBiography record. Observations are created by the agent runtime after
// it receives the corresponding eventqueue event.
func RecordBiographyEvent(biographyID int64) (int64, error) {
	return createEvent(model.EventTypeBiography, biographyID)
}

// RecordJinshuEvent creates a memory event record for a jinshu delivery and
// enqueues async embedding generation. content is the jinshu topic + description,
// which is semantically retrievable like a message.
//
// The event type is EventTypeJinshu and ref_id points to the Jinshu record.
// Observations are created by the receiving agent runtime after it processes
// the corresponding eventqueue event.
func RecordJinshuEvent(jinshuID int64, content string) (int64, error) {
	eventID, err := createEvent(model.EventTypeJinshu, jinshuID)
	if err != nil {
		return 0, err
	}

	if EmbeddingAvailable() {
		select {
		case vectorizerCh <- embeddingJob{eventID: eventID, content: content}:
		default:
			applogger.Error("Embedding queue full, embedding generation skipped",
				"event_id", eventID)
		}
	}

	return eventID, nil
}

// RecordWorkCompletedEvent creates a memory event record for a completed work
// and enqueues async embedding generation. content is the episodic gist of the
// work (guidance, status, output/error, duration) assembled by the producer —
// the works table row itself only carries the description and status, so the
// gist text passed here is the full retrievable content.
//
// The event type is EventTypeWorkCompleted and ref_id points to the Work
// record. Observations are created by the agent runtime after it processes
// the corresponding eventqueue event.
func RecordWorkCompletedEvent(workID int64, content string) (int64, error) {
	eventID, err := createEvent(model.EventTypeWorkCompleted, workID)
	if err != nil {
		return 0, err
	}

	if EmbeddingAvailable() {
		select {
		case vectorizerCh <- embeddingJob{eventID: eventID, content: content}:
		default:
			applogger.Error("Embedding queue full, embedding generation skipped",
				"event_id", eventID)
		}
	}

	return eventID, nil
}

// RecordPSDigestEvent creates a memory event record for a private-space
// session digest and enqueues async embedding generation. content is the
// digest text persisted in the ps_digests table.
//
// The event type is EventTypePSDigest and ref_id points to the PSDigest
// record. Observations are created by the agent runtime after it processes
// the corresponding eventqueue event.
func RecordPSDigestEvent(digestID int64, content string) (int64, error) {
	eventID, err := createEvent(model.EventTypePSDigest, digestID)
	if err != nil {
		return 0, err
	}

	if EmbeddingAvailable() {
		select {
		case vectorizerCh <- embeddingJob{eventID: eventID, content: content}:
		default:
			applogger.Error("Embedding queue full, embedding generation skipped",
				"event_id", eventID)
		}
	}

	return eventID, nil
}

// ---------------------------------------------------------------------------
// internal — embedding background loop
// ---------------------------------------------------------------------------

// startEventVectorization runs the embedding generation loop. Drains
// remaining jobs when ctx is cancelled, then returns.
func startEventVectorization(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			drainVectorizerRemaining(ctx)
			return
		case job := <-vectorizerCh:
			if err := storeEventEmbedding(ctx, job.eventID, job.content); err != nil {
				applogger.Error("Failed to store event embedding",
					"event_id", job.eventID, "error", err)
			}
		}
	}
}

// drainVectorizerRemaining processes any queued embedding jobs before
// shutdown.
func drainVectorizerRemaining(ctx context.Context) {
	drainCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), vectorizerDrainTimeout)
	defer cancel()
	for drainCtx.Err() == nil {
		select {
		case job := <-vectorizerCh:
			if err := storeEventEmbedding(drainCtx, job.eventID, job.content); err != nil {
				applogger.Error("Failed to store event embedding (drain)",
					"event_id", job.eventID, "error", err)
			}
		default:
			return
		}
	}
}
