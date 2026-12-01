package scripts

import (
	"fmt"

	"gorm.io/gorm"

	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/eventqueue"
)

// Convert4 converts reminder storage and pending payloads before consumers start.
// It runs in the migration transaction; a failed conversion rolls back entirely.
func Convert4(tx *gorm.DB, _ string) error {
	if err := tx.AutoMigrate(&model.Alarm{}); err != nil {
		return err
	}
	if tx.Migrator().HasTable("scheduled_events") {
		if err := tx.Exec(`INSERT INTO alarms (id,person_id,trigger_at,reminder,status,created_at,updated_at)
 SELECT id,person_id,trigger_at,message,status,created_at,updated_at FROM scheduled_events`).Error; err != nil {
			return err
		}
	}
	var pending []model.AgentEventBuffer
	if err := tx.Where("event_type = ?", eventqueue.EventTypeAlarm).Find(&pending).Error; err != nil {
		return err
	}
	for _, row := range pending {
		queued, err := eventqueue.Deserialize(row)
		if err != nil {
			return fmt.Errorf("alarm delivery %d payload: %w", row.ID, err)
		}
		var event model.Event
		if err := tx.Where("id = ? AND event_type = ?", row.EventID, model.EventTypeAlarm).Take(&event).Error; err != nil {
			return fmt.Errorf("alarm delivery %d source: %w", row.ID, err)
		}
		var alarm model.Alarm
		if err := tx.Where("id = ? AND person_id = ?", event.RefID, row.PersonID).Take(&alarm).Error; err != nil {
			return fmt.Errorf("alarm delivery %d owner: %w", row.ID, err)
		}
		payload := &eventqueue.AlarmPayload{AlarmID: alarm.ID, Reminder: alarm.Reminder, TriggerAt: alarm.TriggerAt, FiredAt: event.CreatedAt}
		queued.SessionID = 0
		queued.Payload = payload
		encoded, err := eventqueue.Serialize(queued)
		if err != nil {
			return err
		}
		if err := tx.Model(&model.AgentEventBuffer{}).Where("id = ?", row.ID).Updates(map[string]any{"session_id": 0, "payload_json": encoded}).Error; err != nil {
			return err
		}
	}
	if tx.Migrator().HasTable("scheduled_events") {
		return tx.Migrator().DropTable("scheduled_events")
	}
	return nil
}
