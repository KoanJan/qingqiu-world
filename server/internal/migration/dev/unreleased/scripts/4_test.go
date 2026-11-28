package scripts

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/eventqueue"
)

// Convert both old modes in every state, including queued terminal reminders.
// Payload contents are deliberately stale: authoritative origin and time come
// from the retained Event and Alarm, never old prepared outward-facing text.
func TestConvert4PreservesReminderHistoryAndQueuedIdentity(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "upgrade.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.ScheduledEvent{}, &model.Event{}, &model.AgentEventBuffer{}, &model.ActionEffect{}); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 4, 8, 8, 41, 0, time.UTC)
	for i := int64(1); i <= 6; i++ {
		state := []model.ScheduledEventStatus{model.ScheduledEventStatusPending, model.ScheduledEventStatusTriggered, model.ScheduledEventStatusCancelled}[(i-1)%3]
		row := model.ScheduledEvent{ID: i, PersonID: 7, SessionID: 12, TriggerAt: at.Add(-48 * time.Hour), Message: "My earlier intention", Status: state, Action: model.ScheduledEventActionFullPipeline, CreatedAt: at.Add(-72 * time.Hour), UpdatedAt: at}
		if i > 3 {
			row.Action = model.ScheduledEventActionSendMessage
			row.ActionContent = "Prepared outward text"
			row.ExpressionInstruction = "Speak now"
		}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	source := model.Event{ID: 20, EventType: model.EventTypeAlarm, RefID: 5, CreatedAt: at}
	if err := db.Create(&source).Error; err != nil {
		t.Fatal(err)
	}
	buffer := model.AgentEventBuffer{ID: 30, PersonID: 7, EventID: 20, EventType: int(eventqueue.EventTypeAlarm), SessionID: 12, PayloadJSON: `{"ScheduledEventID":5,"Message":"stale","Action":1,"ActionContent":"Prepared outward text"}`, CreatedAt: at}
	if err := db.Create(&buffer).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Event{ID: 21, EventType: model.EventTypeAlarm, RefID: 2, CreatedAt: at}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.AgentEventBuffer{ID: 31, PersonID: 7, EventID: 21, EventType: int(eventqueue.EventTypeAlarm), SessionID: 12, PayloadJSON: `{"payload":{"ScheduledEventID":2,"Message":"old note"},"trigger_action":{"Background":"Earlier background","Reason":"Earlier reason"}}`, CreatedAt: at}).Error; err != nil {
		t.Fatal(err)
	}
	effect := model.ActionEffect{ActionID: 100, EffectType: model.ActionEffectAlarm, EffectID: 5}
	if err := db.Create(&effect).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error { return Convert4(tx, "") }); err != nil {
		t.Fatal(err)
	}
	if db.Migrator().HasTable("scheduled_events") {
		t.Fatal("legacy table remains")
	}
	var alarms []model.Alarm
	if err := db.Order("id").Find(&alarms).Error; err != nil {
		t.Fatal(err)
	}
	if len(alarms) != 6 {
		t.Fatalf("alarms=%+v", alarms)
	}
	for i, alarm := range alarms {
		if alarm.ID != int64(i+1) || alarm.PersonID != 7 || alarm.Reminder != "My earlier intention" || int(alarm.Status) != []int{0, 1, -1}[i%3] || !alarm.TriggerAt.Equal(at.Add(-48*time.Hour)) || !alarm.CreatedAt.Equal(at.Add(-72*time.Hour)) || !alarm.UpdatedAt.Equal(at) {
			t.Fatalf("changed history: %+v", alarm)
		}
	}
	if err := db.First(&buffer, 30).Error; err != nil {
		t.Fatal(err)
	}
	queued, err := eventqueue.Deserialize(buffer)
	if err != nil {
		t.Fatal(err)
	}
	payload := queued.Payload.(*eventqueue.AlarmPayload)
	if queued.EventID != 20 || queued.SessionID != 0 || payload.AlarmID != 5 || payload.Reminder != "My earlier intention" || !payload.FiredAt.Equal(at) || !payload.TriggerAt.Equal(alarms[4].TriggerAt) {
		t.Fatalf("queued=%+v payload=%+v", queued, payload)
	}
	if err := db.First(&effect, effect.ID).Error; err != nil || effect.EffectID != 5 {
		t.Fatalf("lost link: %+v %v", effect, err)
	}
	var wrapped model.AgentEventBuffer
	if err := db.First(&wrapped, 31).Error; err != nil {
		t.Fatal(err)
	}
	restored, err := eventqueue.Deserialize(wrapped)
	if err != nil || restored.TriggerAction == nil || restored.TriggerAction.Background != "Earlier background" || restored.TriggerAction.Reason != "Earlier reason" {
		t.Fatalf("lost delivery provenance: %+v %v", restored, err)
	}
	// A repeat after the committed conversion is safe and preserves deliveries.
	if err := db.Transaction(func(tx *gorm.DB) error { return Convert4(tx, "") }); err != nil {
		t.Fatal(err)
	}
	var count int64
	db.Model(&model.Alarm{}).Count(&count)
	if count != 6 {
		t.Fatalf("repeat created %d alarms", count)
	}
}

func TestConvert4RollsBackWhenQueuedOriginCannotBeResolved(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "rollback.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.ScheduledEvent{}, &model.Event{}, &model.AgentEventBuffer{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.ScheduledEvent{ID: 1, PersonID: 7, Message: "Keep me"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.AgentEventBuffer{PersonID: 7, EventID: 999, EventType: int(eventqueue.EventTypeAlarm), PayloadJSON: `{}`}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error { return Convert4(tx, "") }); err == nil {
		t.Fatal("orphan delivery silently migrated")
	}
	if !db.Migrator().HasTable("scheduled_events") || db.Migrator().HasTable("alarms") {
		t.Fatal("partial upgrade committed")
	}
}
