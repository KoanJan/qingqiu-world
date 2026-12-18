package main

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/eventqueue"
)

// Verify real startup, migration, shutdown and restart: a returned delivery must
// stay removed even without Observation/Decision, while an undecodable pending
// row and an absent recipient's row remain durable. This does not judge LLMs.
func TestQueueDeliverySurvivesRealServerRestart(t *testing.T) {
	root := isolatedServerRoot(t, "qingqiu-eventqueue-restart-")
	dataRoot := filepath.Join(root, "product")
	start := func(label string) func() {
		_, stop := startIsolatedServer(t, root, dataRoot, label)
		return stop
	}
	stop := start("initialize")
	stop()
	db, err := gorm.Open(sqlite.Open(filepath.Join(dataRoot, "db", "database.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	defer sqlDB.Close()
	sqlDB.SetMaxOpenConns(1)
	persons := []model.Person{{Name: "Subscribed restart agent", Type: model.PersonTypeAI}, {Name: "Absent restart agent", Type: model.PersonTypeAI}}
	if err := db.Create(&persons).Error; err != nil {
		t.Fatal(err)
	}
	// Missing LLM config stops business processing deterministically after retrieval.
	if err := db.Create(&model.AgentConfig{PersonID: persons[0].ID, LLMConfigID: 0}).Error; err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for i, personID := range []int64{persons[0].ID, persons[0].ID, persons[1].ID} {
		event := model.Event{EventType: model.EventTypeSystemNotification, PayloadJSON: `"Restart fixture"`}
		if err := db.Create(&event).Error; err != nil {
			t.Fatal(err)
		}
		encoded, err := eventqueue.Serialize(&eventqueue.AgentEvent{Type: eventqueue.EventTypeSystemNotification, EventID: event.ID, Payload: "Restart fixture"})
		if err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			encoded = "{"
		}
		row := model.AgentEventBuffer{PersonID: personID, EventType: int(eventqueue.EventTypeSystemNotification), EventID: event.ID, PayloadJSON: encoded}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		ids = append(ids, row.ID)
	}
	stop = start("consume")
	deadline := time.Now().Add(10 * time.Second)
	for {
		var n int64
		if err := db.Model(&model.AgentEventBuffer{}).Where("id = ?", ids[0]).Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Runtime did not retrieve committed delivery")
		}
		time.Sleep(25 * time.Millisecond)
	}
	stop()
	stop = start("restart")
	stop()
	var rows []model.AgentEventBuffer
	if err := db.Order("id").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].ID != ids[1] || rows[1].ID != ids[2] {
		t.Fatalf("restart rows=%+v; expected remaining IDs %v", rows, ids[1:])
	}
	var n int64
	if err := db.Model(&model.Event{}).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("queue removed business Event history: %d", n)
	}
	if err := db.Model(&model.AgentObservation{}).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("fixture unexpectedly reached Observation")
	}
	if err := db.Model(&model.Decision{}).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("fixture unexpectedly reached Decision")
	}
	t.Log("Real server startup and restart retained only the two remaining rows; removed delivery stayed absent without Observation or Decision")
}
