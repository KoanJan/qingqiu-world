package runtime

import (
	"context"
	"errors"
	"fmt"

	"gorm.io/gorm"
	"qingqiu-world-server/internal/database"
	applogger "qingqiu-world-server/internal/logger"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/eventqueue"
	"qingqiu-world-server/internal/service/memory"
	"qingqiu-world-server/internal/service/world"
)

// alarmOriginContext follows the existing private creation effect. An alarm
// has no conversation of its own; a readable originating message may identify
// a current reply destination without turning the reminder into that message.
func alarmOriginContext(ctx context.Context, personID int64, event *eventqueue.AgentEvent) string {
	payload, ok := event.Payload.(*eventqueue.AlarmPayload)
	if !ok || payload == nil {
		return "Alarm origin is unknown: the reminder payload is unavailable."
	}
	var source struct {
		model.Action
		OriginEventID int64
	}
	result := database.DB.WithContext(ctx).Table("actions AS a").Select("a.*, d.event_id AS origin_event_id").
		Joins("JOIN decisions AS d ON d.id = a.decision_id").
		Joins("JOIN action_effects AS e ON e.action_id = a.id").
		Joins("JOIN alarms AS alarm ON alarm.id = e.effect_id AND alarm.person_id = d.person_id").
		Where("d.person_id = ? AND a.type = ? AND e.effect_type = ? AND e.effect_id = ?", personID, model.ActionTypeCreateAlarm, model.ActionEffectAlarm, payload.AlarmID).
		Order("a.id").Take(&source)
	if result.Error != nil {
		if !errors.Is(result.Error, gorm.ErrRecordNotFound) {
			applogger.Error("alarm origin lookup failed", "alarm_id", payload.AlarmID, "person_id", personID, "error", result.Error)
		}
		return "Alarm origin is unknown: no readable creation record is available."
	}
	text := fmt.Sprintf("You created this reminder at %s. Your understanding then: %q. Your reason then: %q. These describe your earlier intention.", world.FormatTime(source.CreatedAt), shortContextText(source.Background, 400), shortContextText(source.Reason, 250))
	if source.OriginEventID == 0 {
		return text + " It arose from your own heartbeat, without an external triggering event."
	}
	description, err := memory.DescribeObservedEvent(ctx, personID, source.OriginEventID)
	if err != nil {
		applogger.Info("alarm originating event unavailable", "alarm_id", payload.AlarmID, "event_id", source.OriginEventID, "error", err)
		return text + " The originating event is unavailable under your current observation and access scope; its conversation is unknown."
	}
	text += " Originating event: " + shortContextText(description, 700)
	var origin model.Event
	if err := database.DB.WithContext(ctx).First(&origin, source.OriginEventID).Error; err != nil {
		applogger.Error("alarm origin event reload failed", "alarm_id", payload.AlarmID, "error", err)
		return text
	}
	if origin.EventType != model.EventTypeMessage {
		return text
	}
	// DescribeObservedEvent already checked observation and membership. Check
	// membership again with the live Session before presenting it as a destination.
	var message model.Message
	if err := database.DB.WithContext(ctx).First(&message, origin.RefID).Error; err != nil {
		applogger.Error("alarm origin message reload failed", "alarm_id", payload.AlarmID, "error", err)
		return text
	}
	var count int64
	if err := database.DB.WithContext(ctx).Table("sessions AS s").Joins("JOIN participant_sessions AS p ON p.session_id = s.id").
		Where("s.id = ? AND s.status = ? AND p.participant_id = ?", message.SessionID, model.SessionStatusActive, personID).Count(&count).Error; err != nil {
		applogger.Error("alarm source conversation access failed", "alarm_id", payload.AlarmID, "error", err)
	} else if count > 0 {
		text += fmt.Sprintf(" Its source conversation (session_id=%d) is currently accessible as a possible reply destination.", message.SessionID)
	}
	return text
}
