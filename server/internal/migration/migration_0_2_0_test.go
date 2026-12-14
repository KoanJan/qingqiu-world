package migration

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"qingqiu-world-server/internal/config"
	"qingqiu-world-server/internal/database"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/eventqueue"
)

func TestReleaseMigration_0_2_0_KeepsAlarmIdentityAndClearsOrphans(t *testing.T) {
	db := releasedDatabase_0_1_21(t)
	trigger := time.Date(2030, 1, 2, 4, 5, 6, 123000000, time.FixedZone("old", 8*60*60))
	for _, record := range []any{
		&model.AgentState{PersonID: 1, Energy: 47, SleepSince: "2025-01-01"},
		&model.AgentState{PersonID: 2, Energy: 52, SleepSince: "2025-01-01"},
		&model.ScheduledEvent{ID: 31, PersonID: 2, TriggerAt: trigger, Message: "current reminder", Status: model.ScheduledEventStatusTriggered},
		&model.Event{ID: 51, EventType: model.EventTypeAlarm, RefID: 31, CreatedAt: trigger.Add(time.Minute)},
		&model.AgentEventBuffer{ID: 61, PersonID: 1, EventType: 4, EventID: 0, PayloadJSON: "legacy"},
		&model.AgentEventBuffer{ID: 62, PersonID: 2, EventType: 4, EventID: 0, PayloadJSON: "legacy"},
		&model.AgentEventBuffer{ID: 63, PersonID: 2, EventType: 4, EventID: 51, SessionID: 10, PayloadJSON: `{"ScheduledEventID":31,"Message":"old cached reminder"}`},
		&model.AgentEventBuffer{ID: 64, PersonID: 2, EventType: 4, EventID: 51, SessionID: 20, PayloadJSON: `{"payload":{"ScheduledEventID":31,"Message":"another cached reminder"},"trigger_action":{"Reason":"preserved provenance"}}`},
	} {
		if err := db.Create(record).Error; err != nil {
			t.Fatal(err)
		}
	}
	Run()
	Run()
	var rows []model.AgentEventBuffer
	if err := db.Find(&rows).Error; err != nil || len(rows) != 1 || rows[0].ID != 63 || rows[0].EventID != 51 || rows[0].SessionID != 0 {
		t.Fatalf("deliveries = %+v, %v", rows, err)
	}
	queued, err := eventqueue.Deserialize(rows[0])
	if err != nil || queued.TriggerAction == nil || queued.TriggerAction.Reason != "preserved provenance" {
		t.Fatalf("delivery = %+v, %v", queued, err)
	}
	payload := queued.Payload.(*eventqueue.AlarmPayload)
	if payload.AlarmID != 31 || payload.Reminder != "current reminder" || !payload.TriggerAt.Equal(trigger) {
		t.Fatalf("alarm payload = %+v", payload)
	}
	var states []model.AgentState
	if err := db.Order("person_id").Find(&states).Error; err != nil || len(states) != 2 || states[0].SleepSince != "" || states[0].Energy != 47 || states[1].SleepSince == "" || states[1].Energy != 52 {
		t.Fatalf("agent states = %+v %v", states, err)
	}
	var versions int64
	if err := db.Model(&model.DBVersion{}).Where("version = ?", config.AppVersion).Count(&versions).Error; err != nil || versions != 1 {
		t.Fatalf("release markers = %d, %v", versions, err)
	}
}

func TestReadSourceVersionPreservesHistorical_0_1_0_Marker(t *testing.T) {
	db := startupTestDB(t)
	if err := db.Migrator().CreateTable(&model.DBVersion{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.DBVersion{Version: "0.0.35"}).Error; err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(config.Get().DataRoot, "db", "database.db")
	if path != config.Get().DatabaseURL() {
		t.Fatal(path)
	}
	source, err := ReadSourceVersion(config.Get().DataRoot)
	if err != nil || source != "0.1.0" {
		t.Fatalf("source = %q, %v", source, err)
	}
	if getDBVersion() != "0.0.35" || database.DB != db {
		t.Fatal("read-only classification changed the database")
	}
}

func TestReadSourceVersionRejectsUnregisteredRelease(t *testing.T) {
	db := releasedDatabase_0_1_21(t)
	const unknown = "0.1.99"
	if err := db.Create(&model.DBVersion{Version: unknown}).Error; err != nil {
		t.Fatal(err)
	}
	source, err := ReadSourceVersion(config.Get().DataRoot)
	if source != "" || err == nil || !strings.Contains(err.Error(), "unrecognized database release "+unknown) {
		t.Fatalf("source = %q, error = %v", source, err)
	}
	if version := getDBVersion(); version != unknown {
		t.Fatalf("read-only classification changed release to %q", version)
	}
}

func releasedDatabase_0_1_21(t *testing.T) *gorm.DB {
	t.Helper()
	db := startupTestDB(t)
	conn, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	schema, err := os.ReadFile("testdata/0.1.21.sql")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(string(schema)).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.DBVersion{Version: "0.1.21"}).Error; err != nil {
		t.Fatal(err)
	}
	return db
}

func expectReleaseMigrationFailure(t *testing.T, reason string) {
	t.Helper()
	defer func() {
		if cause := recover(); cause == nil || !strings.Contains(fmt.Sprint(cause), reason) {
			t.Fatalf("expected migration failure containing %q, got %v", reason, cause)
		}
	}()
	Run()
}
