package runtime

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"qingqiu-world-server/internal/config"
	"qingqiu-world-server/internal/database"
	"qingqiu-world-server/internal/migration"
	"qingqiu-world-server/internal/migration/dev/testrun"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/eventqueue"
	"qingqiu-world-server/internal/service/world"
)

// Each child executes the real released initialization/upgrade lifecycle
// before queue initialization and runtime alarm recovery. There is no model
// configuration or fake runtime in this persistence test.
func TestAlarmUpgradeProcessChild(t *testing.T) {
	root := os.Getenv("QINGQIU_ALARM_UPGRADE_ROOT")
	if root == "" {
		return
	}
	config.Init()
	runner, err := testrun.Open(filepath.Join(root, "test-migrations.json"), filepath.Join(root, "product"))
	if err != nil {
		t.Fatal(err)
	}
	database.Init()
	db := database.DB
	sqlDB, _ := db.DB()
	defer sqlDB.Close()
	if err := world.InitTime(db, filepath.Join(root, "product")); err != nil {
		t.Fatal(err)
	}
	migration.Run()
	if err := runner.Apply(db, filepath.Join(root, "product")); err != nil {
		t.Fatal(err)
	}
	eventqueue.Init()
	defer CancelAlarms()
	recoverAlarms()
}

func TestAlarmUpgradeAndRestartPreserveTerminalStateAndDeliveryIDs(t *testing.T) {
	root := t.TempDir()
	product := filepath.Join(root, "product")
	if err := os.MkdirAll(filepath.Join(product, "db"), 0755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(product, "db", "database.db")
	db, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile(filepath.Join("..", "..", "migration", "testdata", "0.1.21.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(string(schema)).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.DBVersion{Version: "0.1.21"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(product, "tz.txt"), []byte("UTC"), 0644); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Second)
	if err := db.Create(&model.Person{ID: 7, Name: "Upgrade owner", Type: model.PersonTypeAI}).Error; err != nil {
		t.Fatal(err)
	}
	for id := int64(1); id <= 6; id++ {
		status := []model.ScheduledEventStatus{model.ScheduledEventStatusPending, model.ScheduledEventStatusTriggered, model.ScheduledEventStatusCancelled}[(id-1)%3]
		mode := model.ScheduledEventActionFullPipeline
		if id > 3 {
			mode = model.ScheduledEventActionSendMessage
		}
		row := model.ScheduledEvent{ID: id, PersonID: 7, SessionID: 99, TriggerAt: at, Message: "Earlier intention", Status: status, Action: mode, ActionContent: "Must never send automatically", ExpressionInstruction: "Old instruction", CreatedAt: at.Add(-time.Hour), UpdatedAt: at}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&model.Event{ID: 20, EventType: model.EventTypeAlarm, RefID: 5, CreatedAt: at.Add(time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	// Insert against the released queue schema, whose index is not yet unique.
	if err := db.Exec(`INSERT INTO agent_event_buffers(person_id,event_type,session_id,event_id,payload_json,created_at,updated_at) VALUES(7,?,99,20,?,?,?)`, int(eventqueue.EventTypeAlarm), `{"ScheduledEventID":5,"Message":"Earlier intention","Action":1,"ActionContent":"Must never send automatically"}`, at, at).Error; err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.Close()
	var firstIDs []int64
	for pass := 0; pass < 2; pass++ {
		child := exec.Command(os.Args[0], "-test.run=^TestAlarmUpgradeProcessChild$")
		child.Env = append(os.Environ(), "QINGQIU_ALARM_UPGRADE_ROOT="+root, "DATA_ROOT="+product, "AOS_ROOT=", "AOS_META_ROOT=", "JINSHU_ROOT=")
		output, err := child.CombinedOutput()
		if err != nil {
			t.Fatalf("startup %d: %v\n%s", pass, err, output)
		}
		db, err = gorm.Open(sqlite.Open(dbPath), &gorm.Config{})
		if err != nil {
			t.Fatal(err)
		}
		if db.Migrator().HasTable("scheduled_events") {
			t.Fatal("old scheduling structure remains")
		}
		var rows []model.Alarm
		db.Order("id").Find(&rows)
		if len(rows) != 6 {
			t.Fatalf("alarms=%+v", rows)
		}
		for _, row := range rows {
			expected := model.AlarmStatusTriggered
			if row.ID%3 == 0 {
				expected = model.AlarmStatusCancelled
			}
			if row.Status != expected || row.Reminder != "Earlier intention" || !row.TriggerAt.Equal(at) {
				t.Fatalf("changed terminal state or note: %+v", row)
			}
		}
		var pending []model.AgentEventBuffer
		if err := db.Order("id").Find(&pending).Error; err != nil {
			t.Fatal(err)
		}
		ids := make([]int64, 0, len(pending))
		for _, row := range pending {
			event, err := eventqueue.Deserialize(row)
			if err != nil {
				t.Fatal(err)
			}
			p, ok := event.Payload.(*eventqueue.AlarmPayload)
			if !ok || event.SessionID != 0 || p.Reminder != "Earlier intention" || !p.TriggerAt.Equal(at) || p.FiredAt.IsZero() {
				t.Fatalf("old execution data survived: %+v", event)
			}
			ids = append(ids, row.EventID)
		}
		if pass == 0 {
			firstIDs = ids
			if len(ids) != 3 || ids[0] != 20 {
				t.Fatalf("lost or duplicated reminder occurrences: %v", ids)
			}
		} else if !reflect.DeepEqual(firstIDs, ids) {
			t.Fatalf("restart rearmed terminal alarms: first=%v second=%v", firstIDs, ids)
		}
		var messages int64
		db.Model(&model.Message{}).Count(&messages)
		if messages != 0 {
			t.Fatal("upgrade submitted prepared outward content")
		}
		sqlDB, _ = db.DB()
		sqlDB.Close()
	}
	// A new queue after those process boundaries reads the migrated Event identity.
	db, err = gorm.Open(sqlite.Open(dbPath), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	old := database.DB
	database.DB = db
	defer func() { database.DB = old; sqlDB, _ := db.DB(); sqlDB.Close() }()
	q := eventqueue.Subscribe(7)
	defer eventqueue.Unsubscribe(7)
	for _, id := range firstIDs {
		event, err := q.Next(context.Background())
		if err != nil || event == nil || event.EventID != id {
			t.Fatalf("recovered event=%+v %v want=%d", event, err, id)
		}
	}
	t.Logf("Released 0.1.21 data upgraded and restarted in two processes; retained reminder Event IDs %v", firstIDs)
}
