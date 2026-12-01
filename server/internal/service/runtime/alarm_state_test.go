package runtime

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/action"
	"qingqiu-world-server/internal/service/eventqueue"
)

// The queue is downstream of the state transition. Concurrent fire/cancel
// commits one terminal state; each cancellation still reports what it found.
func TestAlarmFireCancellationRaceAndRepeatedOutcomes(t *testing.T) {
	for _, first := range []string{"race", "fire", "cancel"} {
		t.Run(first, func(t *testing.T) {
			db := deliveryDB(t)
			connections, err := db.DB()
			if err != nil {
				t.Fatal(err)
			}
			connections.SetMaxOpenConns(2)
			alarm := model.Alarm{PersonID: 2, Reminder: "Earlier intention", TriggerAt: time.Now().Add(-time.Hour)}
			if err := db.Create(&alarm).Error; err != nil {
				t.Fatal(err)
			}
			cancel := model.Action{DecisionID: 6, Type: model.ActionTypeCancelAlarm, Status: model.ActionStatusInProgress}
			if err := db.Create(&cancel).Error; err != nil {
				t.Fatal(err)
			}
			var cancelErr error
			switch first {
			case "race":
				var wg sync.WaitGroup
				wg.Add(2)
				go func() { defer wg.Done(); fireAlarm(&alarm) }()
				go func() { defer wg.Done(); cancelErr = cancelAlarm(2, cancel.ID, alarm.ID) }()
				wg.Wait()
			case "fire":
				fireAlarm(&alarm)
				cancelErr = cancelAlarm(2, cancel.ID, alarm.ID)
			case "cancel":
				cancelErr = cancelAlarm(2, cancel.ID, alarm.ID)
				fireAlarm(&alarm)
			}
			if cancelErr != nil {
				t.Fatal(cancelErr)
			}
			var stored model.Alarm
			if err := db.First(&stored, alarm.ID).Error; err != nil {
				t.Fatal(err)
			}
			var events []model.Event
			if err := db.Order("id").Find(&events).Error; err != nil {
				t.Fatal(err)
			}
			fired := 0
			results := 0
			expected := model.AlarmCancellationSucceeded
			if stored.Status == model.AlarmStatusTriggered {
				expected = model.AlarmCancellationAlreadyTriggered
			}
			for _, e := range events {
				switch e.EventType {
				case model.EventTypeAlarm:
					fired++
				case model.EventTypeAlarmCancelled:
					results++
					var payload eventqueue.AlarmCancelledPayload
					if err := json.Unmarshal([]byte(e.PayloadJSON), &payload); err != nil || payload.Outcome != expected {
						t.Fatalf("result %+v %v", payload, err)
					}
				}
			}
			if results != 1 || (stored.Status == model.AlarmStatusTriggered && fired != 1) || (stored.Status == model.AlarmStatusCancelled && fired != 0) {
				t.Fatalf("state=%d fired=%d result=%d", stored.Status, fired, results)
			}
			// A new attempt must report the terminal DB status, even if its result has
			// already been delivered to the runtime's in-memory cache.
			again := model.Action{DecisionID: 6, Type: model.ActionTypeCancelAlarm, Status: model.ActionStatusInProgress}
			if err := db.Create(&again).Error; err != nil {
				t.Fatal(err)
			}
			if err := cancelAlarm(2, again.ID, alarm.ID); err != nil {
				t.Fatal(err)
			}
			var effects []model.ActionEffect
			db.Where("action_id = ?", again.ID).Find(&effects)
			if len(effects) != 1 || effects[0].EffectType != model.ActionEffectSelfHeldEvent {
				t.Fatalf("repeated cancellation changed state: %+v", effects)
			}
			var outcome model.Event
			if err := db.First(&outcome, effects[0].EffectID).Error; err != nil {
				t.Fatal(err)
			}
			var payload eventqueue.AlarmCancelledPayload
			if err := json.Unmarshal([]byte(outcome.PayloadJSON), &payload); err != nil {
				t.Fatal(err)
			}
			if stored.Status == model.AlarmStatusCancelled && payload.Outcome != model.AlarmCancellationAlreadyCancelled {
				t.Fatalf("repeat=%+v", payload)
			}
		})
	}
}

// A missed conditional write must report the reloaded terminal state, not FAILED.
// The callback creates that branch deterministically; actual concurrent writers
// are exercised separately with production's immediate transaction locking.
func TestCancellationMissedUpdateReportsTerminalState(t *testing.T) {
	for _, terminal := range []struct {
		status  model.AlarmStatus
		outcome model.AlarmCancellationOutcome
	}{
		{model.AlarmStatusCancelled, model.AlarmCancellationAlreadyCancelled},
		{model.AlarmStatusTriggered, model.AlarmCancellationAlreadyTriggered},
	} {
		t.Run(terminal.outcome.Label(), func(t *testing.T) {
			db := deliveryDB(t)
			alarm := model.Alarm{PersonID: 2, Reminder: "Check actual outcome", TriggerAt: time.Now().Add(time.Hour)}
			if err := db.Create(&alarm).Error; err != nil {
				t.Fatal(err)
			}
			act := model.Action{DecisionID: 6, Type: model.ActionTypeCancelAlarm, Status: model.ActionStatusInProgress}
			if err := db.Create(&act).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Callback().Update().Before("gorm:update").Register("test:terminal_before_cancel", func(tx *gorm.DB) {
				if tx.Statement.Table == "alarms" {
					tx.AddError(tx.Exec("UPDATE alarms SET status = ? WHERE id = ?", terminal.status, alarm.ID).Error)
				}
			}); err != nil {
				t.Fatal(err)
			}
			(&agentRuntime{agentPersonID: 2}).handleCancelAlarm(action.Action{ID: act.ID, CancelAlarmPlan: &action.CancelAlarmPlan{AlarmID: alarm.ID}})
			var effects []model.ActionEffect
			if err := db.Where("action_id = ?", act.ID).Find(&effects).Error; err != nil || len(effects) != 1 || effects[0].EffectType != model.ActionEffectSelfHeldEvent {
				t.Fatalf("terminal-state effects = %+v, err = %v", effects, err)
			}
			var event model.Event
			if err := db.First(&event, effects[0].EffectID).Error; err != nil || event.EventType != model.EventTypeAlarmCancelled {
				t.Fatalf("result Event = %+v, err = %v", event, err)
			}
			var payload eventqueue.AlarmCancelledPayload
			if err := json.Unmarshal([]byte(event.PayloadJSON), &payload); err != nil || payload.AlarmID != alarm.ID || payload.Outcome != terminal.outcome {
				t.Fatalf("result = %+v, want %v, err = %v", payload, terminal.outcome, err)
			}
			var delivery model.AgentEventBuffer
			if err := db.Where("event_id = ? AND person_id = ?", event.ID, 2).Take(&delivery).Error; err != nil {
				t.Fatal(err)
			}
			var stored model.Alarm
			if err := db.First(&stored, alarm.ID).Error; err != nil || stored.Status != terminal.status {
				t.Fatalf("terminal alarm = %+v, err = %v", stored, err)
			}
			if err := db.First(&act, act.ID).Error; err != nil || act.Status != model.ActionStatusEnded {
				t.Fatalf("cancel action = %+v, err = %v", act, err)
			}
		})
	}
}

func TestConcurrentCancellationsReportWinnerAndAlreadyCancelled(t *testing.T) {
	db := deliveryDB(t)
	connections, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	connections.SetMaxOpenConns(2)
	alarm := model.Alarm{PersonID: 2, Reminder: "Cancel once", TriggerAt: time.Now().Add(time.Hour)}
	if err := db.Create(&alarm).Error; err != nil {
		t.Fatal(err)
	}
	actions := make([]model.Action, 2)
	for i := range actions {
		actions[i] = model.Action{DecisionID: 6, Type: model.ActionTypeCancelAlarm, Status: model.ActionStatusInProgress}
		if err := db.Create(&actions[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	start := make(chan struct{})
	results := make(chan error, len(actions))
	for _, act := range actions {
		go func() {
			<-start
			results <- cancelAlarm(2, act.ID, alarm.ID)
		}()
	}
	close(start)
	for range actions {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	outcomes := make(map[model.AlarmCancellationOutcome]int)
	for _, act := range actions {
		var effects []model.ActionEffect
		if err := db.Where("action_id = ?", act.ID).Find(&effects).Error; err != nil {
			t.Fatal(err)
		}
		for _, effect := range effects {
			if effect.EffectType != model.ActionEffectSelfHeldEvent {
				continue
			}
			var event model.Event
			if err := db.First(&event, effect.EffectID).Error; err != nil {
				t.Fatal(err)
			}
			var payload eventqueue.AlarmCancelledPayload
			if err := json.Unmarshal([]byte(event.PayloadJSON), &payload); err != nil || payload.AlarmID != alarm.ID {
				t.Fatalf("result = %+v, err = %v", payload, err)
			}
			outcomes[payload.Outcome]++
		}
	}
	if len(outcomes) != 2 || outcomes[model.AlarmCancellationSucceeded] != 1 || outcomes[model.AlarmCancellationAlreadyCancelled] != 1 {
		t.Fatalf("concurrent outcomes = %v", outcomes)
	}
	var effects int64
	if err := db.Model(&model.ActionEffect{}).Where("effect_type = ? AND effect_id = ?", model.ActionEffectAlarmCancellation, alarm.ID).Count(&effects).Error; err != nil || effects != 1 {
		t.Fatalf("cancellation effects = %d, err = %v", effects, err)
	}
}

func TestCancellationDeliveryFailureRollsBackAndEmitsFailure(t *testing.T) {
	db := deliveryDB(t)
	alarm := model.Alarm{PersonID: 2, Reminder: "Keep pending", TriggerAt: time.Now().Add(time.Hour)}
	if err := db.Create(&alarm).Error; err != nil {
		t.Fatal(err)
	}
	act := model.Action{DecisionID: 6, Type: model.ActionTypeCancelAlarm, Status: model.ActionStatusInProgress}
	if err := db.Create(&act).Error; err != nil {
		t.Fatal(err)
	}
	// Fail only the successful result, leaving infrastructure able to report failure.
	if err := db.Exec(`CREATE TRIGGER fail_success BEFORE INSERT ON events WHEN NEW.event_type=13 AND NEW.payload_json LIKE '%"Outcome":1%' BEGIN SELECT RAISE(ABORT,'result unavailable'); END`).Error; err != nil {
		t.Fatal(err)
	}
	r := &agentRuntime{agentPersonID: 2}
	r.handleCancelAlarm(action.Action{ID: act.ID, CancelAlarmPlan: &action.CancelAlarmPlan{AlarmID: alarm.ID}})
	var stored model.Alarm
	db.First(&stored, alarm.ID)
	if stored.Status != model.AlarmStatusPending {
		t.Fatal("failed transaction changed status")
	}
	var effects []model.ActionEffect
	db.Where("action_id = ?", act.ID).Find(&effects)
	if len(effects) != 1 || effects[0].EffectType != model.ActionEffectSelfHeldEvent {
		t.Fatalf("effects=%+v", effects)
	}
	var e model.Event
	db.First(&e, effects[0].EffectID)
	var payload eventqueue.AlarmCancelledPayload
	if err := json.Unmarshal([]byte(e.PayloadJSON), &payload); err != nil || payload.Outcome != model.AlarmCancellationFailed {
		t.Fatalf("failure event=%+v %v", payload, err)
	}
	var delivery model.AgentEventBuffer
	if err := db.Where("event_id = ? AND person_id = ?", e.ID, 2).First(&delivery).Error; err != nil {
		t.Fatal(err)
	}
}

func TestAlarmOriginEnforcesObservationAndConversationAccess(t *testing.T) {
	db := deliveryDB(t)
	now := time.Now()
	for _, row := range []any{
		&model.Session{ID: 9}, &model.ParticipantSession{SessionID: 9, ParticipantID: 2},
		&model.Message{ID: 11, SessionID: 9, PersonID: 1, Content: "Private original request"},
		&model.Event{ID: 12, EventType: model.EventTypeMessage, RefID: 11},
		&model.AgentObservation{PersonID: 2, EventID: 12, CreatedAt: now},
		&model.Decision{ID: 13, PersonID: 2, EventID: 12},
		&model.Action{ID: 14, DecisionID: 13, Type: model.ActionTypeCreateAlarm, Background: "Earlier situation", Reason: "Earlier intention"},
		&model.Alarm{ID: 15, PersonID: 2, Reminder: "Remind me"},
		&model.ActionEffect{ActionID: 14, EffectType: model.ActionEffectAlarm, EffectID: 15},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	event := &eventqueue.AgentEvent{Type: eventqueue.EventTypeAlarm, Payload: &eventqueue.AlarmPayload{AlarmID: 15}}
	text := alarmOriginContext(context.Background(), 2, event)
	if !strings.Contains(text, "session_id=9") || !strings.Contains(text, "Private original request") || !strings.Contains(text, "Earlier intention") {
		t.Fatalf("origin missing: %s", text)
	}
	if err := db.Where("session_id = ? AND participant_id = ?", 9, 2).Delete(&model.ParticipantSession{}).Error; err != nil {
		t.Fatal(err)
	}
	text = alarmOriginContext(context.Background(), 2, event)
	if strings.Contains(text, "session_id=9") || strings.Contains(text, "Private original request") || !strings.Contains(text, "unavailable") {
		t.Fatalf("unauthorized source: %s", text)
	}
	text = alarmOriginContext(context.Background(), 3, event)
	if !strings.Contains(text, "unknown") || strings.Contains(text, "Earlier intention") {
		t.Fatalf("another owner's origin: %s", text)
	}
	event.Payload = &eventqueue.AlarmPayload{AlarmID: 999}
	if text := alarmOriginContext(context.Background(), 2, event); !strings.Contains(text, "unknown") {
		t.Fatalf("missing origin=%s", text)
	}
}
