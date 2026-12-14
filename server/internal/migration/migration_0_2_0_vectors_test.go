package migration

import (
	"bytes"
	"slices"
	"testing"

	"qingqiu-world-server/internal/model"
)

func TestReleaseMigration_0_2_0_DiscardsOrphanEventVectors(t *testing.T) {
	db := releasedDatabase_0_1_21(t)
	const orphanMessageEventID int64 = 21
	const missingEventID int64 = 32
	const selfHeldEventID int64 = 31
	for _, record := range []any{
		&model.Message{ID: 1, SessionID: 1, Content: "existing message"},
		&model.Jinshu{ID: 2, FromPersonID: 1, ToPersonID: 2, Topic: "existing delivery"},
		&model.Work{ID: 3, PersonID: 1, SessionID: 1, Description: "existing work"},
		&model.PSDigest{ID: 4, PersonID: 1, Digest: "existing digest"},
		&model.Event{ID: 11, EventType: model.EventTypeMessage, RefID: 1},
		&model.Event{ID: 12, EventType: model.EventTypeJinshu, RefID: 2},
		&model.Event{ID: 13, EventType: model.EventTypeWorkCompleted, RefID: 3},
		&model.Event{ID: 14, EventType: model.EventTypePSDigest, RefID: 4},
		// Each missing reference matches a row in a different source table.
		&model.Event{ID: orphanMessageEventID, EventType: model.EventTypeMessage, RefID: 2},
		&model.Event{ID: 22, EventType: model.EventTypeJinshu, RefID: 3},
		&model.Event{ID: 23, EventType: model.EventTypeWorkCompleted, RefID: 4},
		&model.Event{ID: 24, EventType: model.EventTypePSDigest, RefID: 1},
		&model.Event{ID: selfHeldEventID, EventType: model.EventTypeSystemNotification, PayloadJSON: `{"content":"historical snapshot"}`},
		&model.AgentObservation{ID: 1, PersonID: 1, EventID: orphanMessageEventID},
		&model.Decision{ID: 1, PersonID: 1, EventID: orphanMessageEventID, Thoughts: "historical reaction"},
	} {
		if err := db.Create(record).Error; err != nil {
			t.Fatal(err)
		}
	}
	eventIDs := []int64{11, 12, 13, 14, orphanMessageEventID, 22, 23, 24, selfHeldEventID}
	vectorIDs := append(slices.Clone(eventIDs), missingEventID)
	vector := []byte{0, 0, 128, 63}
	for _, id := range vectorIDs {
		if err := db.Exec("INSERT INTO event_vectors (event_id, embedding, created_at) VALUES (?, ?, CURRENT_TIMESTAMP)", id, vector).Error; err != nil {
			t.Fatal(err)
		}
	}

	// Fail after the cleanup and all conversions to verify the old state survives a retry.
	if err := db.Exec(`CREATE TRIGGER abort_release_version BEFORE INSERT ON db_versions
 WHEN NEW.version = '0.2.0' BEGIN SELECT RAISE(ABORT, 'fixture version write failed'); END`).Error; err != nil {
		t.Fatal(err)
	}
	expectReleaseMigrationFailure(t, "fixture version write failed")
	var beforeRetry []int64
	if err := db.Table("event_vectors").Order("event_id").Pluck("event_id", &beforeRetry).Error; err != nil || !slices.Equal(beforeRetry, vectorIDs) || getDBVersion() != "0.1.21" {
		t.Fatalf("failed upgrade left vectors %v, version %s, error %v", beforeRetry, getDBVersion(), err)
	}
	if err := db.Exec("DROP TRIGGER abort_release_version").Error; err != nil {
		t.Fatal(err)
	}
	Run()
	Run()

	var vectors []model.EventVector
	if err := db.Order("event_id").Find(&vectors).Error; err != nil {
		t.Fatal(err)
	}
	var retainedIDs []int64
	for _, row := range vectors {
		retainedIDs = append(retainedIDs, row.EventID)
		if row.EmbeddingConfigID != 0 || !bytes.Equal(row.Embedding, vector) {
			t.Fatalf("legacy vector %d changed: %+v", row.EventID, row)
		}
	}
	if want := []int64{11, 12, 13, 14, selfHeldEventID}; !slices.Equal(retainedIDs, want) {
		t.Fatalf("retained event vectors = %v, want %v", retainedIDs, want)
	}
	var remainingEvents []int64
	if err := db.Model(&model.Event{}).Order("id").Pluck("id", &remainingEvents).Error; err != nil || !slices.Equal(remainingEvents, eventIDs) {
		t.Fatalf("events after upgrade = %v, error = %v", remainingEvents, err)
	}
	var observation model.AgentObservation
	if err := db.First(&observation, 1).Error; err != nil || observation.EventID != orphanMessageEventID {
		t.Fatalf("observation after upgrade = %+v, error = %v", observation, err)
	}
	var decision model.Decision
	if err := db.First(&decision, 1).Error; err != nil || decision.EventID != orphanMessageEventID {
		t.Fatalf("decision after upgrade = %+v, error = %v", decision, err)
	}
}
