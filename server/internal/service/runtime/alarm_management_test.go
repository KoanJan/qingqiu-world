package runtime

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"qingqiu-world-server/internal/database"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/action"
	"qingqiu-world-server/internal/service/eventqueue"
)

// TestPendingAlarmsCanBeReadAndCancelled covers the resource boundary, the
// timer wake-up, and the durable Action effect without calling an LLM.
func TestPendingAlarmsCanBeReadAndCancelled(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(t.TempDir()+"/alarms.db"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Person{}, &model.Decision{}, &model.Action{}, &model.ActionEffect{}, &model.Alarm{}, &model.Event{}, &model.AgentEventBuffer{}); err != nil {
		t.Fatal(err)
	}
	previous := database.DB
	database.DB = db
	t.Cleanup(func() { database.DB = previous })
	for _, person := range []model.Person{{ID: 1, Name: "Self", Status: model.PersonStatusActive}, {ID: 2, Name: "Other", Status: model.PersonStatusActive}} {
		if err := db.Create(&person).Error; err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().Add(time.Hour).Truncate(time.Second)
	alarms := []model.Alarm{
		{PersonID: 1, TriggerAt: now.Add(time.Hour), Reminder: "I should check my reply", Status: model.AlarmStatusPending},
		{PersonID: 1, TriggerAt: now, Reminder: "I should send the prepared reply", Status: model.AlarmStatusPending},
		{PersonID: 1, TriggerAt: now.Add(2 * time.Hour), Reminder: "Already fired", Status: model.AlarmStatusTriggered},
		{PersonID: 2, TriggerAt: now.Add(3 * time.Hour), Reminder: "Private to another person", Status: model.AlarmStatusPending},
	}
	for i := range alarms {
		if err := db.Create(&alarms[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	read := func(arguments string) []pendingAlarmView {
		t.Helper()
		output, err := executePendingAlarmList(1, arguments)
		if err != nil {
			t.Fatal(err)
		}
		var page struct {
			Items   []pendingAlarmView `json:"items"`
			HasMore bool               `json:"has_more"`
		}
		if err := json.Unmarshal([]byte(output), &page); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(output, "Already fired") || strings.Contains(output, "Private to another person") {
			t.Fatalf("pending list exposed an inaccessible alarm: %s", output)
		}
		return page.Items
	}
	first := read(`{"page_size":1}`)
	if len(first) != 1 || first[0].AlarmID != alarms[1].ID || first[0].Reminder != "I should send the prepared reply" {
		t.Fatalf("first pending page = %+v", first)
	}
	second := read(`{"page":2,"page_size":1}`)
	if len(second) != 1 || second[0].AlarmID != alarms[0].ID {
		t.Fatalf("second pending page = %+v", second)
	}
	decision := model.Decision{PersonID: 1}
	if err := db.Create(&decision).Error; err != nil {
		t.Fatal(err)
	}
	chosen := model.Action{DecisionID: decision.ID, Type: model.ActionTypeCancelAlarm, Status: model.ActionStatusInProgress}
	if err := db.Create(&chosen).Error; err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	if !alarmRegistry.register(alarms[1].ID, &alarmRegistration{cancel: stop, personID: 1}) {
		t.Fatal("could not register alarm waiter")
	}
	if err := cancelAlarm(1, chosen.ID, alarms[1].ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	default:
		t.Fatal("cancelled alarm waiter was not stopped")
	}
	var cancelled model.Alarm
	if err := db.First(&cancelled, alarms[1].ID).Error; err != nil || cancelled.Status != model.AlarmStatusCancelled {
		t.Fatalf("cancelled alarm = %+v, err = %v", cancelled, err)
	}
	var storedAction model.Action
	if err := db.First(&storedAction, chosen.ID).Error; err != nil || storedAction.Status != model.ActionStatusEnded {
		t.Fatalf("cancel action = %+v, err = %v", storedAction, err)
	}
	var effects []model.ActionEffect
	if err := db.Where("action_id = ?", chosen.ID).Find(&effects).Error; err != nil || len(effects) != 2 || effects[0].EffectType != model.ActionEffectAlarmCancellation || effects[0].EffectID != alarms[1].ID {
		t.Fatalf("cancellation effects = %+v, err = %v", effects, err)
	}
	remaining := read(`{}`)
	if len(remaining) != 1 || remaining[0].AlarmID != alarms[0].ID {
		t.Fatalf("cancelled alarm remained visible: %+v", remaining)
	}
	// A new cancellation action observes the terminal state, rather than trying
	// to execute the already-ended original action again.
	repeated := model.Action{DecisionID: decision.ID, Type: model.ActionTypeCancelAlarm, Status: model.ActionStatusInProgress}
	if err := db.Create(&repeated).Error; err != nil {
		t.Fatal(err)
	}
	if err := cancelAlarm(1, repeated.ID, alarms[1].ID); err != nil {
		t.Fatal(err)
	}
	var repeatedEffects []model.ActionEffect
	if err := db.Where("action_id = ?", repeated.ID).Find(&repeatedEffects).Error; err != nil || len(repeatedEffects) != 1 || repeatedEffects[0].EffectType != model.ActionEffectSelfHeldEvent {
		t.Fatalf("repeated cancellation effects = %+v, err = %v", repeatedEffects, err)
	}
	var repeatedEvent model.Event
	if err := db.First(&repeatedEvent, repeatedEffects[0].EffectID).Error; err != nil || repeatedEvent.EventType != model.EventTypeAlarmCancelled || repeatedEvent.ID == effects[1].EffectID {
		t.Fatalf("repeated cancellation event = %+v, err = %v", repeatedEvent, err)
	}
	var repeatedOutcome eventqueue.AlarmCancelledPayload
	if err := json.Unmarshal([]byte(repeatedEvent.PayloadJSON), &repeatedOutcome); err != nil || repeatedOutcome.AlarmID != alarms[1].ID || repeatedOutcome.Outcome != model.AlarmCancellationAlreadyCancelled {
		t.Fatalf("repeated cancellation outcome = %+v, err = %v", repeatedOutcome, err)
	}
	var repeatedDelivery model.AgentEventBuffer
	if err := db.Where("event_id = ? AND person_id = ?", repeatedEvent.ID, 1).Take(&repeatedDelivery).Error; err != nil {
		t.Fatal(err)
	}
	var repeatedAction model.Action
	if err := db.First(&repeatedAction, repeated.ID).Error; err != nil || repeatedAction.Status != model.ActionStatusEnded {
		t.Fatalf("repeated cancellation action = %+v, err = %v", repeatedAction, err)
	}
	if err := cancelAlarm(2, chosen.ID, alarms[0].ID); err == nil {
		t.Fatal("another person used the cancellation action")
	}
	otherAction := model.Action{DecisionID: decision.ID, Type: model.ActionTypeCancelAlarm, Status: model.ActionStatusInProgress}
	if err := db.Create(&otherAction).Error; err != nil {
		t.Fatal(err)
	}
	if err := cancelAlarm(1, otherAction.ID, alarms[2].ID); err != nil {
		t.Fatal(err)
	}
	var failedEffects []model.ActionEffect
	if err := db.Where("action_id = ?", otherAction.ID).Find(&failedEffects).Error; err != nil || len(failedEffects) != 1 || failedEffects[0].EffectType != model.ActionEffectSelfHeldEvent {
		t.Fatalf("failed cancellation recorded an effect: %+v, err = %v", failedEffects, err)
	}
	if actions := filterValidActions([]action.Action{{Type: action.CancelAlarm, CancelAlarmPlan: &action.CancelAlarmPlan{AlarmID: alarms[0].ID}}}, nil, &Situation{Source: SituationSourceInternal}); len(actions) != 1 {
		t.Fatalf("heartbeat could not request alarm cancellation: %+v", actions)
	}
	// A failed effect write must roll the pending-state update back too.
	rollbackAction := model.Action{DecisionID: decision.ID, Type: model.ActionTypeCancelAlarm, Status: model.ActionStatusInProgress}
	if err := db.Create(&rollbackAction).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().DropTable(&model.ActionEffect{}); err != nil {
		t.Fatal(err)
	}
	if err := cancelAlarm(1, rollbackAction.ID, alarms[0].ID); err == nil {
		t.Fatal("cancellation committed without an Action effect")
	}
	var stillPending model.Alarm
	if err := db.First(&stillPending, alarms[0].ID).Error; err != nil || stillPending.Status != model.AlarmStatusPending {
		t.Fatalf("failed cancellation changed alarm status: %+v, err = %v", stillPending, err)
	}
}
