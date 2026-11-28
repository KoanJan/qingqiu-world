package runtime

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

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
