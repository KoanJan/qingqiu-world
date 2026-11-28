package eventqueue

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/world"
)

// TestWorkCompletionDescriptionReportsResult verifies that a successful
// execution does not hide what Focus actually reported to the next Decision.
func TestWorkCompletionDescriptionReportsResult(t *testing.T) {
	event := AgentEvent{Type: EventTypeWorkCompleted, Payload: &WorkCompletedPayload{
		WorkID: 64, Guidance: "Check game files", Status: "success",
		WorkOutput: "The files exist; no further work is needed.",
	}}
	description := event.FormatDescription()
	for _, part := range []string{"work_id=64", "execution status is success", "Focus reported: The files exist; no further work is needed"} {
		if !strings.Contains(description, part) {
			t.Fatalf("completion description omits %q: %s", part, description)
		}
	}
	event.Payload = &WorkCompletedPayload{WorkID: 65, Guidance: "Check game files", Status: "success"}
	if description = event.FormatDescription(); !strings.Contains(description, "No result was reported") {
		t.Fatalf("empty report was presented as a verified result: %s", description)
	}
}

// Queue delay changes the handling perspective, not the stored trigger instant
// or Event identity. The model's old-intention comparison has no delay-cause branch.
func TestQueuedAlarmRetainsTriggerTimeAndUsesCurrentHandlingTime(t *testing.T) {
	intended := world.Now().UTC().Add(-5 * 24 * time.Hour).Truncate(time.Second)
	fired := intended.Add(time.Second)
	original := &AgentEvent{Type: EventTypeAlarm, EventID: 81,
		Payload: &AlarmPayload{AlarmID: 51, Reminder: "An earlier intention", TriggerAt: intended, FiredAt: fired}}
	encoded, err := Serialize(original)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := Deserialize(model.AgentEventBuffer{EventType: int(original.Type), EventID: original.EventID, PayloadJSON: encoded})
	if err != nil {
		t.Fatal(err)
	}
	p := restored.Payload.(*AlarmPayload)
	if restored.EventID != original.EventID || p.AlarmID != 51 || !p.TriggerAt.Equal(intended) || !p.FiredAt.Equal(fired) {
		t.Fatalf("queue replay changed alarm identity or original instants: %+v", restored)
	}
	before := world.Now()
	description := restored.FormatDescription()
	after := world.Now()
	pattern := regexp.MustCompile(`Intended time: ([^;]+); triggered: ([^;]+); handling: ([^;]+); delay: (.+)$`)
	parts := pattern.FindStringSubmatch(description)
	if len(parts) != 5 || parts[1] != world.FormatTime(intended) || parts[2] != world.FormatTime(fired) {
		t.Fatalf("input overwrote intended/firing time: %s", description)
	}
	handling, err := time.Parse(time.RFC3339, parts[3])
	if err != nil || handling.Before(before.Truncate(time.Second)) || handling.After(after) {
		t.Fatalf("handling time is not current: %s (%v)", description, err)
	}
	delay, err := time.ParseDuration(parts[4])
	if err != nil || delay < before.Sub(intended).Round(time.Second) || delay > after.Sub(intended).Round(time.Second) {
		t.Fatalf("delay did not include time spent queued: %s (%v)", description, err)
	}
}
