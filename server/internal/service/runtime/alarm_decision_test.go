package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"qingqiu-world-server/internal/database"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/eventqueue"
	"qingqiu-world-server/internal/service/world"
)

// Exercise real runtime admission, normal external Decide, acceptance, energy,
// and deduplication with deterministic local model outputs. The model stub is
// only a transport fixture; semantic behavior is tested separately through chat.
func TestAlarmExternalDecisionRetainsIdentityAndEnergy(t *testing.T) {
	for index, spec := range []struct {
		energy int
		mode   string
	}{{1, "actions"}, {2, "actions"}, {3, "actions"}, {4, "actions"}, {1, "silence"}, {1, "invalid"}, {1, "failure"}} {
		t.Run(fmt.Sprintf("%d_%s", spec.energy, spec.mode), func(t *testing.T) {
			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Skipf("local HTTP listener unavailable: %v", err)
			}
			requests := 0
			modelServer := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				var request struct {
					Messages []struct {
						Content string `json:"content"`
					} `json:"messages"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
				}
				prompt := request.Messages[0].Content
				for _, text := range []string{"Earlier intention", "Intended time:", "triggered:", "handling:", "delay:", "1 energy point in total", "original external context"} {
					if !strings.Contains(prompt, text) {
						t.Errorf("external alarm prompt missing %q", text)
					}
				}
				if strings.Contains(prompt, "No new external event is happening") {
					t.Error("alarm reconstructed as heartbeat")
				}
				if spec.mode == "failure" {
					http.Error(w, "model unavailable", http.StatusServiceUnavailable)
					return
				}
				result := map[string]any{"thoughts": "Consider current circumstances", "actions": []any{}}
				if spec.mode == "actions" {
					result["actions"] = []any{
						map[string]any{"type": 4, "background": "Earlier intention", "reason": "Reconsider later", "alarm_plan": map[string]any{"trigger_at": "2035-01-01T12:00:00Z", "reminder": "First independent note"}},
						map[string]any{"type": 4, "background": "Earlier intention", "reason": "Remember another matter", "alarm_plan": map[string]any{"trigger_at": "2035-01-02T12:00:00Z", "reminder": "Second independent note"}},
					}
				}
				if spec.mode == "invalid" {
					result["actions"] = []any{map[string]any{"type": 15, "background": "Earlier intention", "reason": "invalid"}}
				}
				args, _ := json.Marshal(result)
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": "tool_calls", "message": map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "decision", "type": "function", "function": map[string]any{"name": "decide", "arguments": string(args)}}}}}}})
			}))
			modelServer.Listener.Close()
			modelServer.Listener = listener
			modelServer.Start()
			defer modelServer.Close()
			db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "runtime.db")), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
			if err != nil {
				t.Fatal(err)
			}
			if err := database.InitializeFreshAt(db, "test-current"); err != nil {
				t.Fatal(err)
			}
			old := database.DB
			database.DB = db
			t.Cleanup(func() { database.DB = old; sqlDB, _ := db.DB(); sqlDB.Close() })
			t.Cleanup(CancelAlarms)
			owner := int64(920000 + index)
			for _, row := range []any{
				&model.Person{ID: owner, Name: "Alarm test", Type: model.PersonTypeAI},
				&model.LLMConfig{ID: 1, Name: "test", BaseURL: modelServer.URL, ModelID: "fixture", APIKey: "test"},
				&model.AgentConfig{ID: 1, PersonID: owner, LLMConfigID: 1},
				&model.AgentState{PersonID: owner, Energy: spec.energy, LastRecoveredDate: world.Today()},
			} {
				if err := db.Create(row).Error; err != nil {
					t.Fatal(err)
				}
			}
			alarm := model.Alarm{PersonID: owner, Reminder: "Earlier intention", TriggerAt: time.Now().Add(-72 * time.Hour), Status: model.AlarmStatusTriggered}
			if err := db.Create(&alarm).Error; err != nil {
				t.Fatal(err)
			}
			occurrence := model.Event{EventType: model.EventTypeAlarm, RefID: alarm.ID, CreatedAt: time.Now().Add(-time.Hour)}
			if err := db.Create(&occurrence).Error; err != nil {
				t.Fatal(err)
			}
			event := &eventqueue.AgentEvent{Type: eventqueue.EventTypeAlarm, EventID: occurrence.ID,
				Payload:       &eventqueue.AlarmPayload{AlarmID: alarm.ID, Reminder: alarm.Reminder, TriggerAt: alarm.TriggerAt, FiredAt: occurrence.CreatedAt},
				TriggerAction: &eventqueue.TriggerAction{Background: "original external context", Reason: "wake later"}}
			queue := eventqueue.Subscribe(owner)
			t.Cleanup(func() { eventqueue.Unsubscribe(owner) })
			if err := eventqueue.AppendTx(db, event, owner); err != nil {
				t.Fatal(err)
			}
			delivered, err := queue.Next(context.Background())
			if err != nil || delivered == nil {
				t.Fatalf("delivery=%+v %v", delivered, err)
			}
			r := &agentRuntime{agentPersonID: owner, agentConfigID: 1, queue: queue}
			if !r.handleEvent(context.Background(), delivered) {
				t.Fatal("alarm could not enter external handling with low energy")
			}
			recalled, recallErr := executeRecallTool(owner, occurrence.ID, "recall_event", `{}`)
			if recallErr != nil || !strings.Contains(recalled, "Earlier intention") || !strings.Contains(recalled, fmt.Sprintf(`"event_id":%d`, occurrence.ID)) {
				t.Fatalf("current Event recall=%s error=%v", recalled, recallErr)
			}
			var state model.AgentState
			if err := db.Where("person_id = ?", owner).First(&state).Error; err != nil {
				t.Fatal(err)
			}
			expected := spec.energy
			if spec.mode == "actions" {
				expected--
			}
			if state.Energy != expected {
				t.Fatalf("energy=%d expected=%d", state.Energy, expected)
			}
			var decisions []model.Decision
			db.Where("person_id = ?", owner).Find(&decisions)
			accepted := spec.mode == "actions" || spec.mode == "silence"
			if accepted {
				if len(decisions) != 1 || decisions[0].EventID != occurrence.ID {
					t.Fatalf("lost original event: %+v", decisions)
				}
				if spec.mode == "silence" && decisions[0].Thoughts == "" {
					t.Fatal("intentional silence has no reasoning")
				}
				calls := requests
				r.handleEvent(context.Background(), delivered)
				if requests != calls {
					t.Fatal("accepted Event called model on replay")
				}
			} else if len(decisions) != 0 {
				t.Fatalf("failed decision became intentional silence: %+v", decisions)
			}
			if spec.mode == "failure" && requests != 1 {
				t.Fatalf("model request failure retried %d times", requests)
			}
			// Recovery must not invent a delivery for an ended failed request just
			// because its Event has no Decision. There are no pending source alarms.
			recoverAlarms()
			var count int64
			db.Model(&model.AgentEventBuffer{}).Where("event_id = ?", occurrence.ID).Count(&count)
			if count != 0 {
				t.Fatal("recovery reconstructed an already-ended attempt")
			}
		})
	}
}
