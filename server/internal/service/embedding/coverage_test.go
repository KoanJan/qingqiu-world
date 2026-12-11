package embedding

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync"
	"testing"
	"time"

	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/llm"

	"gorm.io/gorm"
)

func TestRebuildPublishesWithMissingEventReferences(t *testing.T) {
	db := embeddingTestDB(t)
	ctx := t.Context()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct{ Input []string }
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if !slices.Equal(payload.Input, []string{"retained source", "source lost after claim"}) {
			t.Errorf("unexpected rebuild inputs: %v", payload.Input)
		}
		data := make([]map[string]any, len(payload.Input))
		for i := range data {
			data[i] = map[string]any{"index": i, "embedding": []float32{0, 1}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer provider.Close()

	_, candidate := servingAndCandidate(t, db, provider.URL)
	_, err := UpdateBatchSize(ctx, candidate.ID, 2)
	mustEmbedding(t, err)
	orphans := []model.Event{
		{EventType: model.EventTypeMessage, RefID: 999},
		{EventType: model.EventTypeJinshu, RefID: 999},
		{EventType: model.EventTypeWorkCompleted, RefID: 999},
		{EventType: model.EventTypePSDigest, RefID: 999},
	}
	mustEmbedding(t, db.Create(&orphans).Error)
	messages := []model.Message{{Content: "retained source"}, {Content: "source lost after claim"}}
	mustEmbedding(t, db.Create(&messages).Error)
	events := []model.Event{
		{EventType: model.EventTypeMessage, RefID: messages[0].ID},
		{EventType: model.EventTypeMessage, RefID: messages[1].ID},
	}
	mustEmbedding(t, db.Create(&events).Error)

	task, err := Activate(ctx, candidate.ID)
	mustEmbedding(t, err)
	enumerateAll(t, ctx, task)
	config, entries, err := claimRebuildBatch(db, task)
	mustEmbedding(t, err)
	if len(entries) != len(events) || entries[0].item.SourceID != events[0].ID || entries[1].item.SourceID != events[1].ID {
		t.Fatalf("expected only events with existing sources to be queued: %+v", entries)
	}
	generateRebuildVectors(ctx, db, emptyKB{}, task.ID, config, entries)
	mustEmbedding(t, db.Delete(&messages[1]).Error)
	failed, err := commitRebuildBatch(db, task, entries)
	mustEmbedding(t, err)
	if failed {
		t.Fatal("revalidation failed after the referenced source disappeared")
	}
	mustEmbedding(t, publish(ctx, task, emptyKB{}))
	if ActiveConfigID() != candidate.ID {
		t.Fatal("missing event references blocked publication")
	}
	var vectors []model.EventVector
	mustEmbedding(t, db.Where("embedding_config_id=?", candidate.ID).Find(&vectors).Error)
	if len(vectors) != 1 || vectors[0].EventID != events[0].ID || vectors[0].SourceFingerprint != Fingerprint(messages[0].Content) {
		t.Fatalf("expected a vector for the valid event only: %+v", vectors)
	}
	var count int64
	mustEmbedding(t, db.Model(&model.Event{}).Count(&count).Error)
	if count != int64(len(orphans)+len(events)) {
		t.Fatal("the rebuild deleted historical events")
	}
}

func TestRebuildPropagatesEventSourceDatabaseError(t *testing.T) {
	db := embeddingTestDB(t)
	ctx := t.Context()
	_, candidate := servingAndCandidate(t, db, "http://unused.invalid")
	event := model.Event{EventType: model.EventTypeMessage, RefID: 999}
	mustEmbedding(t, db.Create(&event).Error)
	task, err := Activate(ctx, candidate.ID)
	mustEmbedding(t, err)
	mustEmbedding(t, db.Exec("ALTER TABLE messages RENAME TO unavailable_messages").Error)
	if _, err = scan(ctx, task); err == nil || errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("expected database error from the event source lookup, got %v", err)
	}
}

func TestRebuildIgnoresStaleWorkAndRolledBackNotification(t *testing.T) {
	db := embeddingTestDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	entered, resume := make(chan struct{}), make(chan struct{})
	var release sync.Once
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct{ Input []string }
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
			return
		}
		if payload.Input[0] == "old summary" {
			close(entered)
			select {
			case <-resume:
			case <-r.Context().Done():
				return
			}
		}
		if payload.Input[0] == "old summary" && len(payload.Input) != 2 {
			t.Errorf("initial request did not include both sources: %v", payload.Input)
		}
		data := make([]map[string]any, len(payload.Input))
		for i := range data {
			data[len(data)-i-1] = map[string]any{"index": i, "embedding": []float32{float32(i), 1}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer provider.Close()
	defer release.Do(func() { close(resume) })

	_, b := servingAndCandidate(t, db, provider.URL)
	_, err := UpdateBatchSize(ctx, b.ID, 2)
	mustEmbedding(t, err)
	daily := model.DailyMemory{PersonID: 1, LocalDate: "2026-01-01", Summary: "old summary", Embedding: []byte{}}
	mustEmbedding(t, db.Create(&daily).Error)
	unchanged := model.DailyMemory{PersonID: 1, LocalDate: "2026-01-02", Summary: "unchanged summary", Embedding: []byte{}}
	mustEmbedding(t, db.Create(&unchanged).Error)
	task, err := Activate(ctx, b.ID)
	mustEmbedding(t, err)
	enumerateAll(t, ctx, task)
	result := make(chan error, 1)
	go func() { _, err := work(ctx, task, emptyKB{}); result <- err }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("did not claim the existing source")
	}
	change := func(name string, rollback error) error {
		return db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Model(&daily).Update("summary", name).Error; err != nil {
				return err
			}
			if err := RecordSourceChange(tx, model.EmbeddingDailyMemory, daily.ID, 0, false); err != nil {
				return err
			}
			return rollback
		})
	}
	rolledBack := errors.New("fixture rollback")
	if err := change("rolled back summary", rolledBack); !errors.Is(err, rolledBack) {
		t.Fatalf("expected transaction rollback: %v", err)
	}
	checkItem := func(version int64, state model.EmbeddingItemState) {
		t.Helper()
		var item model.EmbeddingRebuildItem
		mustEmbedding(t, db.Where("task_id=? AND source_kind=? AND source_id=?", task.ID, model.EmbeddingDailyMemory, daily.ID).Take(&item).Error)
		if item.NotifyVersion != version || item.State != state {
			t.Fatalf("work item has version/state %d/%v, want %d/%v", item.NotifyVersion, item.State, version, state)
		}
	}
	checkItem(1, model.EmbeddingRunning)
	mustEmbedding(t, change("committed summary", nil))
	checkItem(2, model.EmbeddingRunning)
	release.Do(func() { close(resume) })
	mustEmbedding(t, <-result)
	checkItem(2, model.EmbeddingPending)
	var count int64
	mustEmbedding(t, db.Model(&model.DailyMemoryVector{}).Where("embedding_config_id=? AND daily_memory_id=?", b.ID, daily.ID).Count(&count).Error)
	if count != 0 {
		t.Fatal("stale worker committed a superseded candidate vector")
	}
	var preserved model.DailyMemoryVector
	mustEmbedding(t, db.Where("embedding_config_id=? AND daily_memory_id=?", b.ID, unchanged.ID).Take(&preserved).Error)
	if preserved.SourceFingerprint != Fingerprint(unchanged.Summary) {
		t.Fatal("the unchanged source in the batch did not complete")
	}
	processed, err := work(ctx, task, emptyKB{})
	mustEmbedding(t, err)
	if !processed {
		t.Fatal("current notification was lost")
	}
	checkItem(2, model.EmbeddingItemDone)
	var vector model.DailyMemoryVector
	mustEmbedding(t, db.Where("embedding_config_id=? AND daily_memory_id=?", b.ID, daily.ID).Take(&vector).Error)
	if vector.SourceFingerprint != Fingerprint("committed summary") {
		t.Fatal("candidate vector does not match latest committed source")
	}
}

func TestRebuildRetryUsesEditedFrozenBatchSize(t *testing.T) {
	db := embeddingTestDB(t)
	ctx := context.Background()
	const upstreamBody = `{"message":"Too many requests"}`
	requestSizes := make(chan int, 10)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct{ Input []string }
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
			return
		}
		requestSizes <- len(payload.Input)
		if len(payload.Input) > 1 {
			w.Header().Set("X-Request-Id", "rebuild-test-request")
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(upstreamBody))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"index": 0, "embedding": []float32{0, 1}}}})
	}))
	defer provider.Close()

	_, candidate := servingAndCandidate(t, db, provider.URL)
	_, err := UpdateBatchSize(ctx, candidate.ID, 2)
	mustEmbedding(t, err)
	daily := model.DailyMemory{PersonID: 1, LocalDate: "2026-01-01", Summary: "daily", Embedding: []byte{}}
	memory := model.CognitiveMemory{Description: "description", Embedding: []byte{}, ImpressionEmbedding: []byte{}}
	mustEmbedding(t, db.Create(&daily).Error)
	mustEmbedding(t, db.Create(&memory).Error)
	version := model.CognitiveMemoryVersion{MemoryID: memory.ID, Revision: 1, ProcessID: 1, Impression: "impression"}
	mustEmbedding(t, db.Create(&version).Error)
	task, err := Activate(ctx, candidate.ID)
	mustEmbedding(t, err)
	enumerateAll(t, ctx, task)
	drainWork(t, ctx, task, emptyKB{})
	status, err := GetStatus(ctx)
	mustEmbedding(t, err)
	if status.Phase != model.EmbeddingFailed || status.ErrorStatus != http.StatusTooManyRequests || status.ErrorMessage != upstreamBody {
		t.Fatalf("rebuild did not preserve the upstream failure: %+v", status)
	}

	updated, err := UpdateBatchSize(ctx, candidate.ID, 1)
	mustEmbedding(t, err)
	if updated.BatchSize != 1 || !updated.Frozen || updated.ProbeStatus != model.EmbeddingProbePassed ||
		updated.EmbeddingDimension != candidate.EmbeddingDimension {
		t.Fatalf("batch edit changed the frozen configuration or its probe: %+v", updated)
	}
	mustEmbedding(t, Retry(ctx, task.ID))
	drainWork(t, ctx, task, emptyKB{})
	if ready, err := readyToPublish(db, task.ID); err != nil || !ready {
		t.Fatalf("successful retry left work behind: ready=%v, err=%v", ready, err)
	}
	mustEmbedding(t, publish(ctx, task, emptyKB{}))
	close(requestSizes)
	var sizes []int
	for size := range requestSizes {
		sizes = append(sizes, size)
	}
	if !slices.Equal(sizes, []int{2, 1, 1, 1}) {
		t.Fatalf("request sizes did not follow the setting, including both memory parts: %v", sizes)
	}
}

func TestRebuildRetryReclaimsRunningAfterResultAndResetFail(t *testing.T) {
	db := embeddingTestDB(t)
	ctx := context.Background()
	_, candidate := servingAndCandidate(t, db, "http://unused.invalid")
	task, err := Activate(ctx, candidate.ID)
	mustEmbedding(t, err)
	mustEmbedding(t, db.Transaction(func(tx *gorm.DB) error {
		return RecordSourceChange(tx, model.EmbeddingDailyMemory, 1, 0, true)
	}))

	// A removal needs no provider call. Interrupt both the acknowledgement
	// and its recovery write to leave the claimed item Running.
	mustEmbedding(t, db.Exec(`CREATE TRIGGER fail_rebuild_acknowledgement BEFORE UPDATE OF state ON embedding_rebuild_items
		WHEN OLD.state=2 BEGIN SELECT RAISE(ABORT, 'fixture acknowledgement unavailable'); END`).Error)
	_, stepErr := work(ctx, task, emptyKB{})
	if stepErr == nil {
		t.Fatal("expected the result and reset writes to fail")
	}
	mustEmbedding(t, db.Exec("DROP TRIGGER fail_rebuild_acknowledgement").Error)
	mustEmbedding(t, setTaskError(db, task, 0, stepErr))
	var item model.EmbeddingRebuildItem
	mustEmbedding(t, db.Where("task_id=?", task.ID).Take(&item).Error)
	if item.State != model.EmbeddingRunning {
		t.Fatalf("fixture did not leave an abandoned Running item: %v", item.State)
	}

	mustEmbedding(t, Retry(ctx, task.ID))
	drainWork(t, ctx, task, emptyKB{})
	mustEmbedding(t, publish(ctx, task, emptyKB{}))
	if ActiveConfigID() != candidate.ID {
		t.Fatal("retry did not recover the abandoned item and publish the candidate")
	}
}

func TestRebuildRequestTimeoutRetries(t *testing.T) {
	timedOut := &url.Error{Op: "Post", Err: context.DeadlineExceeded}
	finalTimeout := &url.Error{Op: "Post", Err: context.DeadlineExceeded}
	throttled := &llm.EmbeddingHTTPError{Status: http.StatusTooManyRequests}
	for _, test := range []struct {
		name       string
		failures   []error
		cancelTask bool
		wantCalls  int
		wantError  error
	}{
		{name: "third attempt succeeds", failures: []error{timedOut, timedOut}, wantCalls: 3},
		{name: "retry limit returns final failure", failures: []error{timedOut, timedOut, finalTimeout}, wantCalls: 3, wantError: finalTimeout},
		{name: "429 stops retries", failures: []error{timedOut, throttled}, wantCalls: 2, wantError: throttled},
		{name: "cancelled switch stops retries", failures: []error{timedOut}, cancelTask: true, wantCalls: 1, wantError: timedOut},
	} {
		t.Run(test.name, func(t *testing.T) {
			db := embeddingTestDB(t)
			ctx := context.Background()
			_, candidate := servingAndCandidate(t, db, "http://unused.invalid")
			task, err := Activate(ctx, candidate.ID)
			mustEmbedding(t, err)
			texts := []string{"same input"}
			calls := 0
			vectors, err := embedRebuildBatch(ctx, db.WithContext(ctx), task.ID, func(_ context.Context, inputs []string) ([][]float32, error) {
				if !slices.Equal(inputs, texts) {
					t.Fatalf("retry changed the inputs: %v", inputs)
				}
				calls++
				if test.cancelTask && calls == 1 {
					mustEmbedding(t, Cancel(ctx, task.ID))
				}
				if calls <= len(test.failures) {
					return nil, test.failures[calls-1]
				}
				return [][]float32{{1, 0}}, nil
			}, texts)
			if calls != test.wantCalls || err != test.wantError {
				t.Fatalf("requests=%d, error=%v, want %d requests and error %v", calls, err, test.wantCalls, test.wantError)
			}
			if err == nil && (len(vectors) != 1 || !slices.Equal(vectors[0], []float32{1, 0})) {
				t.Fatalf("retry lost the successful result: %v", vectors)
			}
		})
	}
}

func TestRebuildCoversCommittedDomainChangesAfterEnumeration(t *testing.T) {
	db := embeddingTestDB(t)
	ctx := context.Background()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct{ Input []string }
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
			return
		}
		data := make([]map[string]any, len(payload.Input))
		for i := range data {
			data[i] = map[string]any{"index": i, "embedding": []float32{0, 1}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer provider.Close()
	_, b := servingAndCandidate(t, db, provider.URL)
	var (
		daily      = model.DailyMemory{PersonID: 1, LocalDate: "2026-01-01", Summary: "old daily", Embedding: []byte{}}
		cognitive  = model.CognitiveMemory{Description: "cognitive description", Embedding: []byte{}, ImpressionEmbedding: []byte{}}
		experience = model.AgentExperience{Description: "old private experience"}
		public     = model.PublicExperience{Description: "retired public experience", Status: model.PublicExperienceStatusActive}
		doc        = model.Document{KnowledgeBaseID: 1, Status: model.DocumentStatusProcessing}
	)
	for _, row := range []any{&daily, &cognitive, &experience, &public, &doc} {
		mustEmbedding(t, db.Create(row).Error)
	}
	oldVersion := model.CognitiveMemoryVersion{MemoryID: cognitive.ID, Revision: 1, ProcessID: 1, Impression: "old impression"}
	mustEmbedding(t, db.Create(&oldVersion).Error)
	chunk := model.DocumentChunk{DocumentID: doc.ID, KnowledgeBaseID: 1, RevisionID: 1, SearchText: "was processing during scan"}
	mustEmbedding(t, db.Create(&chunk).Error)
	task, err := Activate(ctx, b.ID)
	mustEmbedding(t, err)
	storage := &observedChunk{}
	enumerateAll(t, ctx, task)
	drainWork(t, ctx, task, storage)
	if storage.id != 0 {
		t.Fatal("scanning indexed a document before its revision became Ready")
	}

	newVersion := model.CognitiveMemoryVersion{MemoryID: cognitive.ID, Revision: 2, ProcessID: 2, Impression: "current impression"}
	message := model.Message{Content: "late event payload"}
	var event model.Event
	mustEmbedding(t, db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&message).Error; err != nil {
			return err
		}
		event = model.Event{EventType: model.EventTypeMessage, RefID: message.ID}
		if err := tx.Create(&event).Error; err != nil {
			return err
		}
		if err := RecordSourceChange(tx, model.EmbeddingEvent, event.ID, 0, false); err != nil {
			return err
		}
		for _, edit := range []struct {
			row          any
			column, text string
			kind         model.EmbeddingSourceKind
			id           int64
		}{{&daily, "summary", "new daily", model.EmbeddingDailyMemory, daily.ID},
			{&experience, "description", "new private experience", model.EmbeddingAgentExperience, experience.ID}} {
			if err := tx.Model(edit.row).Update(edit.column, edit.text).Error; err != nil {
				return err
			}
			if err := RecordSourceChange(tx, edit.kind, edit.id, 0, false); err != nil {
				return err
			}
		}
		if err := tx.Create(&newVersion).Error; err != nil {
			return err
		}
		if err := RecordSourceChange(tx, model.EmbeddingCognitiveMemory, cognitive.ID, 0, false); err != nil {
			return err
		}
		if err := tx.Delete(&public).Error; err != nil {
			return err
		}
		if err := RecordSourceChange(tx, model.EmbeddingPublicExperience, public.ID, 0, true); err != nil {
			return err
		}
		if err := tx.Model(&doc).Updates(map[string]any{"status": model.DocumentStatusReady, "active_revision_id": chunk.RevisionID}).Error; err != nil {
			return err
		}
		return RecordKBChunks(tx, []model.DocumentChunk{chunk}, chunk.RevisionID)
	}))
	drainWork(t, ctx, task, storage)
	if storage.id != chunk.ID || storage.fingerprint != Fingerprint(chunk.SearchText) {
		t.Fatal("publication would miss the chunk that became Ready after scanning")
	}
	for _, want := range []struct {
		kind model.EmbeddingSourceKind
		id   int64
		text string
	}{
		{model.EmbeddingEvent, event.ID, message.Content},
		{model.EmbeddingDailyMemory, daily.ID, "new daily"},
		{model.EmbeddingCognitiveMemory, cognitive.ID, cognitive.Description},
		{model.EmbeddingAgentExperience, experience.ID, "new private experience"},
		{model.EmbeddingPublicExperience, public.ID, ""},
	} {
		spec := specFor(want.kind)
		var fingerprints []string
		mustEmbedding(t, db.Table(spec.vectorTable).Where("embedding_config_id=? AND "+spec.vectorColumn+"=?", b.ID, want.id).
			Pluck("source_fingerprint", &fingerprints).Error)
		if want.text == "" {
			if len(fingerprints) != 0 {
				t.Fatalf("deleted source %d still has candidate vector", want.id)
			}
		} else if len(fingerprints) != 1 || fingerprints[0] != Fingerprint(want.text) {
			t.Fatalf("source kind %d did not rebuild its latest input", want.kind)
		}
	}
	var versions []model.CognitiveMemoryVersionVector
	mustEmbedding(t, db.Where("embedding_config_id=?", b.ID).Find(&versions).Error)
	if len(versions) != 1 || versions[0].CognitiveMemoryVersionID != newVersion.ID ||
		versions[0].SourceFingerprint != Fingerprint(newVersion.Impression) {
		t.Fatal("cognitive candidate did not replace the old impression")
	}
	mustEmbedding(t, db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&chunk).Update("deleted", 1).Error; err != nil {
			return err
		}
		chunk.Deleted = 1
		return RecordKBChunks(tx, []model.DocumentChunk{chunk}, 0)
	}))
	drainWork(t, ctx, task, storage)
	if storage.id != chunk.ID || storage.fingerprint != "" || !storage.removed {
		t.Fatal("deleted KB chunk was not removed from the candidate")
	}
	mustEmbedding(t, publish(ctx, task, storage))
	if ActiveConfigID() != b.ID {
		t.Fatal("rebuilt candidate did not publish")
	}
}

type observedChunk struct {
	emptyKB
	id          int64
	fingerprint string
	removed     bool
}

func (s *observedChunk) Store(_ context.Context, _, _, chunkID int64, fingerprint string, vector []float32) error {
	s.id, s.fingerprint, s.removed = chunkID, fingerprint, len(vector) == 0
	return nil
}

func enumerateAll(t *testing.T, ctx context.Context, task model.EmbeddingSwitchTask) {
	t.Helper()
	for {
		more, err := scan(ctx, task)
		mustEmbedding(t, err)
		if !more {
			return
		}
	}
}

func drainWork(t *testing.T, ctx context.Context, task model.EmbeddingSwitchTask, storage KBStorage) {
	t.Helper()
	for {
		more, err := work(ctx, task, storage)
		mustEmbedding(t, err)
		if !more {
			return
		}
	}
}
