package runtime

import (
	"qingqiu-world-server/internal/service/action"
	"testing"
)

func TestCreateAlarmRequiresReminderAndExplicitTimezone(t *testing.T) {
	decision := action.Action{AlarmPlan: &action.AlarmPlan{TriggerAt: "2030-01-01T12:00:00", Reminder: "Remember the meeting."}}
	if isValidCreateAlarmAction(decision) {
		t.Fatal("alarm without timezone was accepted")
	}
	decision.AlarmPlan.TriggerAt = "2030-01-01T12:00:00Z"
	if !isValidCreateAlarmAction(decision) {
		t.Fatal("alarm with explicit UTC timezone was rejected")
	}
	decision.AlarmPlan.Reminder = "  "
	if isValidCreateAlarmAction(decision) {
		t.Fatal("empty reminder was accepted")
	}
}
