package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"qingqiu-world-server/internal/database"
	"qingqiu-world-server/internal/dops"
	applogger "qingqiu-world-server/internal/logger"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/world"
)

// eventSourceContent resolves the authoritative domain row for lexical
// indexing. Its person IDs are source data, not agent-facing speaker labels.
// A self-held Event retains its original JSON snapshot.
func eventSourceContent(event model.Event) (string, time.Time, error) {
	return eventSourceContentContext(context.Background(), event)
}

// eventSourceContentContext resolves a source under the caller's cancellation.
func eventSourceContentContext(ctx context.Context, event model.Event) (string, time.Time, error) {
	if event.RefID == 0 {
		if event.PayloadJSON == "" {
			return "", time.Time{}, fmt.Errorf("event %d has no source", event.ID)
		}
		if event.EventType == model.EventTypeSystemNotification {
			return systemNotificationText(event), event.CreatedAt, nil
		}
		if event.EventType == model.EventTypeAlarmCancelled {
			text, err := alarmCancellationText(event)
			return text, event.CreatedAt, err
		}
		return event.PayloadJSON, event.CreatedAt, nil
	}
	switch event.EventType {
	case model.EventTypeMessage:
		var row model.Message
		if err := database.DB.WithContext(ctx).First(&row, event.RefID).Error; err != nil {
			return "", time.Time{}, err
		}
		return fmt.Sprintf("Person %d said in session %d: %s", row.PersonID, row.SessionID, row.Content), row.CreatedAt, nil
	case model.EventTypeBiography:
		var row model.AgentBiography
		if err := database.DB.WithContext(ctx).First(&row, event.RefID).Error; err != nil {
			return "", time.Time{}, err
		}
		return row.Content, event.CreatedAt, nil
	case model.EventTypeJinshu, model.EventTypeJinshuSent:
		var row model.Jinshu
		if err := database.DB.WithContext(ctx).First(&row, event.RefID).Error; err != nil {
			return "", time.Time{}, err
		}
		return fmt.Sprintf("Jinshu from person %d to person %d, topic %s, description %s", row.FromPersonID, row.ToPersonID, row.Topic, row.Description), event.CreatedAt, nil
	case model.EventTypeWorkCompleted:
		var row model.Work
		if err := database.DB.WithContext(ctx).First(&row, event.RefID).Error; err != nil {
			return "", time.Time{}, err
		}
		content := fmt.Sprintf("Work %d completion event for %s; current status %d", row.ID, row.Description, row.Status)
		var handoff model.FocusHandoff
		// Only a handoff already recorded when the Event occurred can describe
		// that observation. A later handoff must remain a separate source.
		result := database.DB.WithContext(ctx).Where("work_id = ? AND person_id = ? AND created_at <= ?", row.ID, row.PersonID, event.CreatedAt).
			Order("created_at DESC, id DESC").Limit(1).Find(&handoff)
		if result.Error != nil {
			return "", time.Time{}, result.Error
		}
		if result.RowsAffected > 0 {
			content += "; Focus reported: " + handoff.Summary
		} else {
			content += "; no Focus result was recorded by this Event"
		}
		return content, event.CreatedAt, nil
	case model.EventTypePSDigest:
		var row model.PSDigest
		if err := database.DB.WithContext(ctx).First(&row, event.RefID).Error; err != nil {
			return "", time.Time{}, err
		}
		return "Private-space digest: " + row.Digest, event.CreatedAt, nil
	case model.EventTypeAlarm:
		var row model.Alarm
		if err := database.DB.WithContext(ctx).First(&row, event.RefID).Error; err != nil {
			return "", time.Time{}, err
		}
		return fmt.Sprintf("Your earlier reminder %q was intended for %s and triggered at %s.", row.Reminder, world.FormatTime(row.TriggerAt), world.FormatTime(event.CreatedAt)), event.CreatedAt, nil
	default:
		return "", time.Time{}, fmt.Errorf("unsupported referenced event type %d", event.EventType)
	}
}

// systemNotificationText decodes the message held by a self-contained
// SystemNotification Event. Its snapshot is a JSON string; an unreadable one is
// logged and replaced so raw storage data never reaches a recollection.
func systemNotificationText(event model.Event) string {
	var message string
	if err := json.Unmarshal([]byte(event.PayloadJSON), &message); err != nil || strings.TrimSpace(message) == "" {
		applogger.Error("memory: invalid system notification payload", "event_id", event.ID, "error", err)
		return "A notice reached you, but its wording was unreadable."
	}
	return message
}

// presentedPersonName resolves one participant relative to the observer. A
// missing identity is logged and stays unknown instead of becoming a bare ID.
func presentedPersonName(ctx context.Context, observerID, personID, eventID int64) string {
	if personID == observerID {
		return "You"
	}
	names, err := dops.GetPersonNamesContext(ctx, []int64{personID})
	if err != nil {
		applogger.Error("memory: event participant identity unavailable", "event_id", eventID, "person_id", personID, "error", err)
		return "Unknown person"
	}
	if name := names[personID]; name != "" {
		return name
	}
	applogger.Error("memory: event participant identity missing", "event_id", eventID, "person_id", personID)
	return "Unknown person"
}

// FormatChatSpeech presents the speaker and their words as one complete claim.
// Callers place the conversation and time outside this claim so record IDs do
// not appear to identify the speaker.
func FormatChatSpeech(speaker, content string) string {
	return fmt.Sprintf("%s said: %q.", speaker, content)
}

// presentedEventContent turns an observed source into a statement addressed to
// its observer. The neutral source text above remains stable for indexing.
// withRecordIDs keeps references that follow-up recall tools accept; a dated
// retrospective omits them so they cannot enter a remembered account.
func presentedEventContent(ctx context.Context, observerID int64, event model.Event, withRecordIDs bool) (string, time.Time, error) {
	if err := ctx.Err(); err != nil {
		return "", time.Time{}, err
	}
	if event.RefID == 0 {
		content, occurred, err := eventSourceContentContext(ctx, event)
		if err != nil {
			return "", time.Time{}, err
		}
		if event.EventType == model.EventTypeSystemNotification || event.EventType == model.EventTypeAlarmCancelled {
			return content, occurred, nil
		}
		return "(recorded JSON payload) " + content, occurred, nil
	}
	switch event.EventType {
	case model.EventTypeMessage:
		var message model.Message
		if err := database.DB.WithContext(ctx).First(&message, event.RefID).Error; err != nil {
			return "", time.Time{}, err
		}
		if withRecordIDs {
			return fmt.Sprintf("Chat message from session (session_id=%d) — %s", message.SessionID, FormatChatSpeech(presentedPersonName(ctx, observerID, message.PersonID, event.ID), message.Content)), message.CreatedAt, nil
		}
		return "Chat message — " + FormatChatSpeech(presentedPersonName(ctx, observerID, message.PersonID, event.ID), message.Content), message.CreatedAt, nil
	case model.EventTypeJinshu, model.EventTypeJinshuSent:
		var row model.Jinshu
		if err := database.DB.WithContext(ctx).First(&row, event.RefID).Error; err != nil {
			return "", time.Time{}, err
		}
		sender := presentedPersonName(ctx, observerID, row.FromPersonID, event.ID)
		recipient := presentedPersonName(ctx, observerID, row.ToPersonID, event.ID)
		if row.ToPersonID == observerID {
			recipient = "you"
		}
		if withRecordIDs {
			return fmt.Sprintf("Jinshu (jinshu_id=%d) — %s sent it to %s about %q: %q.", row.ID, sender, recipient, row.Topic, row.Description), event.CreatedAt, nil
		}
		return fmt.Sprintf("Jinshu — %s sent it to %s about %q: %q.", sender, recipient, row.Topic, row.Description), event.CreatedAt, nil
	case model.EventTypeWorkCompleted:
		var work model.Work
		if err := database.DB.WithContext(ctx).First(&work, event.RefID).Error; err != nil {
			return "", time.Time{}, err
		}
		content := fmt.Sprintf("A work completion was reported for %q.", work.Description)
		if withRecordIDs {
			content = fmt.Sprintf("A work completion event was recorded for %q (work_id=%d). The work's current status is %s.", work.Description, work.ID, work.Status.Label())
		}
		var handoff model.FocusHandoff
		result := database.DB.WithContext(ctx).Where("work_id = ? AND person_id = ? AND created_at <= ?", work.ID, work.PersonID, event.CreatedAt).
			Order("created_at DESC, id DESC").Limit(1).Find(&handoff)
		if result.Error != nil {
			return "", time.Time{}, result.Error
		}
		if result.RowsAffected > 0 {
			content += " Focus reported: " + handoff.Summary
		} else {
			content += " No Focus result was recorded at that time."
		}
		return content, event.CreatedAt, nil
	default:
		return eventSourceContentContext(ctx, event)
	}
}

// presentedEventText keeps a fully attributed message or Jinshu readable as a
// sentence; other events still need their source type to explain the payload.
func presentedEventText(event model.Event, content string) string {
	switch event.EventType {
	case model.EventTypeMessage, model.EventTypeJinshu, model.EventTypeJinshuSent, model.EventTypeWorkCompleted:
		return content
	default:
		return fmt.Sprintf("%s: %s", eventTypeName(event.EventType), content)
	}
}

// readObservedEvent applies the same ownership and current source permissions
// for every presentation of one person's observed event.
func readObservedEvent(ctx context.Context, personID, eventID int64) (model.Event, error) {
	var event model.Event
	if err := database.DB.WithContext(ctx).First(&event, eventID).Error; err != nil {
		return event, err
	}
	allowed, err := canReadEvent(ctx, personID, event)
	if err != nil {
		return event, err
	}
	if !allowed {
		return event, fmt.Errorf("person %d cannot read event %d", personID, eventID)
	}
	return event, nil
}

// DescribeObservedEvent reads one authoritative event for a short-lived
// cognitive context. It keeps reported outcomes attributed to their source.
func DescribeObservedEvent(ctx context.Context, personID, eventID int64) (string, error) {
	event, err := readObservedEvent(ctx, personID, eventID)
	if err != nil {
		return "", err
	}
	content, _, err := presentedEventContent(ctx, personID, event, true)
	if err != nil {
		return "", err
	}
	return presentedEventText(event, content), nil
}

// DescribeObservedEventAsExperience presents a chat message like a dialogue
// line with its actual sender. Other observed sources keep their event wording.
// The CognitiveLoop entry preview uses this form; date summaries use the
// identifier-free dailyObservedEvent instead.
func DescribeObservedEventAsExperience(ctx context.Context, personID int64, ownerName string, eventID int64) (string, error) {
	event, err := readObservedEvent(ctx, personID, eventID)
	if err != nil {
		return "", err
	}
	if event.EventType != model.EventTypeMessage {
		content, _, err := presentedEventContent(ctx, personID, event, true)
		if err != nil {
			return "", err
		}
		return presentedEventText(event, content), nil
	}
	var message model.Message
	if err := database.DB.WithContext(ctx).First(&message, event.RefID).Error; err != nil {
		return "", err
	}
	speaker := ownerName + " (self)"
	if message.PersonID != personID {
		speaker = presentedPersonName(ctx, personID, message.PersonID, event.ID)
	}
	return fmt.Sprintf("Chat message from session (session_id=%d) — %s [%s] said: %q", message.SessionID, speaker, world.FormatTime(message.CreatedAt), message.Content), nil
}

// dailyChatCounterpart names the other participants of a chat session so a
// message the observer wrote can still say whom it was addressed to. An
// unresolvable identity is logged and omitted rather than becoming a bare ID.
func dailyChatCounterpart(ctx context.Context, personID, sessionID, eventID int64) string {
	var participantIDs []int64
	if err := database.DB.WithContext(ctx).Model(&model.ParticipantSession{}).
		Where("session_id = ? AND participant_id <> ?", sessionID, personID).
		Order("participant_id").Pluck("participant_id", &participantIDs).Error; err != nil {
		applogger.Error("memory: chat counterpart lookup failed", "event_id", eventID, "session_id", sessionID, "error", err)
		return ""
	}
	if len(participantIDs) == 0 {
		return ""
	}
	names, err := dops.GetPersonNamesContext(ctx, participantIDs)
	if err != nil {
		applogger.Error("memory: chat counterpart identity unavailable", "event_id", eventID, "session_id", sessionID, "error", err)
		return ""
	}
	named := make([]string, 0, len(participantIDs))
	for _, id := range participantIDs {
		name := strings.TrimSpace(names[id])
		if name == "" {
			applogger.Error("memory: chat counterpart identity missing", "event_id", eventID, "person_id", id)
			continue
		}
		named = append(named, name)
	}
	return strings.Join(named, " and ")
}

// dailyObservedEvent presents one observed source for a dated retrospective.
// Speaker attribution and content remain, while record identifiers and
// second-level clock precision are omitted so they cannot enter a remembered
// account. A self-set reminder contributes only the fact that it went off; its
// stored note is an instruction for the future, not something that happened.
func dailyObservedEvent(ctx context.Context, personID int64, ownerName string, at time.Time, eventID int64) (string, error) {
	event, err := readObservedEvent(ctx, personID, eventID)
	if err != nil {
		return "", err
	}
	if event.EventType == model.EventTypeMessage {
		var message model.Message
		if err := database.DB.WithContext(ctx).First(&message, event.RefID).Error; err != nil {
			return "", err
		}
		speaker := ownerName + " (self)"
		if message.PersonID != personID {
			speaker = presentedPersonName(ctx, personID, message.PersonID, event.ID)
			return fmt.Sprintf("%s [%s] said: %q", speaker, dailyClock(message.CreatedAt), message.Content), nil
		}
		// A conversation needs both sides; naming the addressee keeps the
		// counterpart from becoming an unnamed "other person" in the account.
		if counterpart := dailyChatCounterpart(ctx, personID, message.SessionID, event.ID); counterpart != "" {
			return fmt.Sprintf("%s [%s] said to %s: %q", speaker, dailyClock(message.CreatedAt), counterpart, message.Content), nil
		}
		return fmt.Sprintf("%s [%s] said: %q", speaker, dailyClock(message.CreatedAt), message.Content), nil
	}
	if event.EventType == model.EventTypeAlarm {
		return fmt.Sprintf("[%s] A reminder you had set for yourself went off.", dailyClock(at)), nil
	}
	if event.EventType == model.EventTypeSystemNotification {
		content, _, err := presentedEventContent(ctx, personID, event, false)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("[%s] %s", dailyClock(at), content), nil
	}
	content, _, err := presentedEventContent(ctx, personID, event, false)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("[%s] %s", dailyClock(at), presentedEventText(event, content)), nil
}

// canReadEvent checks both observation and the current domain authorization.
func canReadEvent(ctx context.Context, personID int64, event model.Event) (bool, error) {
	var observed int64
	if err := database.DB.WithContext(ctx).Model(&model.AgentObservation{}).Where("person_id = ? AND event_id = ?", personID, event.ID).Count(&observed).Error; err != nil {
		return false, err
	}
	if observed == 0 {
		return false, nil
	}
	if event.RefID == 0 {
		return true, nil
	}
	switch event.EventType {
	case model.EventTypeMessage:
		var row model.Message
		if err := database.DB.WithContext(ctx).First(&row, event.RefID).Error; err != nil {
			return false, err
		}
		return canReadSessionContext(ctx, personID, row.SessionID)
	case model.EventTypeJinshu:
		var row model.Jinshu
		if err := database.DB.WithContext(ctx).First(&row, event.RefID).Error; err != nil {
			return false, err
		}
		return row.ToPersonID == personID, nil
	case model.EventTypeJinshuSent:
		var row model.Jinshu
		if err := database.DB.WithContext(ctx).First(&row, event.RefID).Error; err != nil {
			return false, err
		}
		return row.FromPersonID == personID, nil
	case model.EventTypeWorkCompleted:
		var row model.Work
		if err := database.DB.WithContext(ctx).First(&row, event.RefID).Error; err != nil {
			return false, err
		}
		return row.PersonID == personID, nil
	case model.EventTypeBiography:
		var row model.AgentBiography
		if err := database.DB.WithContext(ctx).First(&row, event.RefID).Error; err != nil {
			return false, err
		}
		return row.PersonID == personID, nil
	case model.EventTypePSDigest:
		var row model.PSDigest
		if err := database.DB.WithContext(ctx).First(&row, event.RefID).Error; err != nil {
			return false, err
		}
		return row.PersonID == personID, nil
	case model.EventTypeAlarm:
		var row model.Alarm
		if err := database.DB.WithContext(ctx).First(&row, event.RefID).Error; err != nil {
			return false, err
		}
		return row.PersonID == personID, nil
	default:
		return false, fmt.Errorf("no authorization rule for event type %d", event.EventType)
	}
}

// readRecallItem reloads an authoritative source and rechecks access after
// candidate selection. Its text describes recorded claims and outcomes without
// treating an Action's intention as proof that the intended effect occurred.
func readRecallItem(personID int64, kind model.MemorySourceKind, id int64) (RecallItem, bool, error) {
	item := RecallItem{SourceKind: kind, SourceID: id}
	switch kind {
	case model.MemorySourceEvent:
		var event model.Event
		if err := database.DB.First(&event, id).Error; err != nil {
			return item, false, err
		}
		allowed, err := canReadEvent(context.Background(), personID, event)
		if err != nil || !allowed {
			return item, false, err
		}
		content, occurred, err := presentedEventContent(context.Background(), personID, event, true)
		if err != nil {
			return item, false, err
		}
		item.OccurredAt = occurred
		item.Text = "Observed: " + limitRecallText(presentedEventText(event, content))
		if event.EventType == model.EventTypeMessage {
			item.Text = limitRecallText(content)
		}
		if !strings.HasSuffix(item.Text, ".") && !strings.HasSuffix(item.Text, "!") && !strings.HasSuffix(item.Text, "?") {
			item.Text += "."
		}
		var decision model.Decision
		lookup := database.DB.Where("person_id = ? AND event_id = ?", personID, event.ID).Limit(1).Find(&decision)
		if lookup.Error != nil {
			return item, false, lookup.Error
		}
		if lookup.RowsAffected > 0 {
			item.Text += fmt.Sprintf(" You later made a decision about this event (decision_id=%d).", decision.ID)
		}
		effectType, effectID := event.EffectTarget()
		if effectID > 0 {
			var origins []model.ActionEffect
			if err := database.DB.Table("action_effects").Select("action_effects.*").
				Joins("JOIN actions ON actions.id = action_effects.action_id").
				Joins("JOIN decisions ON decisions.id = actions.decision_id").
				Where("decisions.person_id = ? AND action_effects.effect_type = ? AND action_effects.effect_id = ?", personID, effectType, effectID).
				Limit(5).Find(&origins).Error; err != nil {
				return item, false, err
			}
			for _, origin := range origins {
				item.Text += fmt.Sprintf(" This record resulted from your action (action_id=%d).", origin.ActionID)
			}
		}
	case model.MemorySourceAction:
		var row model.Action
		if err := database.DB.First(&row, id).Error; err != nil {
			return item, false, err
		}
		var decision model.Decision
		if err := database.DB.First(&decision, row.DecisionID).Error; err != nil {
			return item, false, err
		}
		if decision.PersonID != personID {
			return item, false, nil
		}
		item.OccurredAt = row.CreatedAt
		status := "ongoing"
		if row.Status == model.ActionStatusEnded {
			status = "ended"
		}
		item.Text = fmt.Sprintf("You chose to %s (decision_id=%d).", row.Type.Label(), decision.ID)
		if decision.EventID > 0 {
			item.Text += fmt.Sprintf(" This decision responded to an event (event_id=%d).", decision.EventID)
		}
		item.Text += fmt.Sprintf(" This action's recorded status is %s.", status)
		if row.Background != "" {
			item.Text += fmt.Sprintf(" Your understanding at the time: %q.", limitRecallText(row.Background))
		}
		if row.Reason != "" {
			item.Text += fmt.Sprintf(" Your stated reason: %q.", limitRecallText(row.Reason))
		}
		if row.PlanJSON != "" {
			item.Text += " Plan (JSON): " + limitRecallText(row.PlanJSON)
		}
		var effects []model.ActionEffect
		var effectCount int64
		if err := database.DB.Model(&model.ActionEffect{}).Where("action_id = ?", row.ID).Count(&effectCount).Error; err != nil {
			return item, false, err
		}
		if err := database.DB.Where("action_id = ?", row.ID).Limit(10).Find(&effects).Error; err != nil {
			return item, false, err
		}
		if effectCount > 0 {
			item.Text += fmt.Sprintf(" %d result link(s) were recorded:", effectCount)
		}
		for _, effect := range effects {
			item.Text += fmt.Sprintf(" Recorded %s effect (%s=%d).", effectTypeName(effect.EffectType), effectTargetIDName(effect.EffectType), effect.EffectID)
		}
		if effectCount > int64(len(effects)) {
			item.Text += " Further result links are not shown."
		}
	case model.MemorySourceWork:
		var row model.Work
		if err := database.DB.First(&row, id).Error; err != nil {
			return item, false, err
		}
		if row.PersonID != personID {
			return item, false, nil
		}
		item.OccurredAt = row.CreatedAt
		item.Text = fmt.Sprintf("Your work on %q (work_id=%d) currently has status %s.", limitRecallText(row.Description), row.ID, row.Status.Label())
		if row.SessionID > 0 {
			item.Text += fmt.Sprintf(" It originated in a conversation (session_id=%d).", row.SessionID)
		}
		if row.Status == model.WorkStatusRunning {
			item.Text += fmt.Sprintf(" Focus phase: %s.", row.FocusPhase.Label())
		}
		var effects []model.ActionEffect
		var originCount int64
		if err := database.DB.Model(&model.ActionEffect{}).Where("effect_type = ? AND effect_id = ?", model.ActionEffectWork, row.ID).Count(&originCount).Error; err != nil {
			return item, false, err
		}
		if err := database.DB.Where("effect_type = ? AND effect_id = ?", model.ActionEffectWork, row.ID).Limit(10).Find(&effects).Error; err != nil {
			return item, false, err
		}
		for _, effect := range effects {
			var action model.Action
			if err := database.DB.First(&action, effect.ActionID).Error; err == nil {
				item.Text += fmt.Sprintf(" You started it through an action (action_id=%d). That action came from a decision (decision_id=%d).", action.ID, action.DecisionID)
			}
		}
		if originCount > int64(len(effects)) {
			item.Text += " Further origin links are not shown."
		}
	case model.MemorySourceFocusHandoff:
		var row model.FocusHandoff
		if err := database.DB.First(&row, id).Error; err != nil {
			return item, false, err
		}
		if row.PersonID != personID {
			return item, false, nil
		}
		item.OccurredAt = row.CreatedAt
		item.Text = fmt.Sprintf("Focus reported on your work (work_id=%d).", row.WorkID)
		if row.SessionID > 0 {
			item.Text += fmt.Sprintf(" That work originated in a conversation (session_id=%d).", row.SessionID)
		}
		item.Text += fmt.Sprintf(" The handoff's recorded status is %s.", handoffStatusName(row.Status))
		for _, detail := range []struct{ label, value string }{
			{"Orientation", row.Orientation}, {"Summary", row.Summary}, {"Recorded findings", row.ConfirmedFindings},
			{"Artifact references", row.ArtifactReferences}, {"Unresolved", row.Unresolved}, {"Next step", row.NextStep},
		} {
			if detail.value != "" {
				item.Text += " " + detail.label + ": " + limitRecallText(detail.value) + "."
			}
		}
	default:
		return item, false, fmt.Errorf("unknown memory source kind %d", kind)
	}
	return item, true, nil
}

// limitRecallText bounds source excerpts by runes and marks omitted content.
func limitRecallText(s string) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) > 600 {
		return string(runes[:600]) + " [text abbreviated; original source has more]"
	}
	return s
}

// eventTypeName labels an Event's source for a human-readable recall result.
func eventTypeName(t model.EventType) string {
	switch t {
	case model.EventTypeMessage:
		return "chat message"
	case model.EventTypeBiography:
		return "biography"
	case model.EventTypeJinshu:
		return "jinshu delivery"
	case model.EventTypeWorkCompleted:
		return "work completion"
	case model.EventTypePSDigest:
		return "private-space digest"
	case model.EventTypeAlarm:
		return "alarm"
	case model.EventTypeJinshuListed:
		return "received-jinshu list"
	case model.EventTypeJinshuSent:
		return "jinshu sending result"
	case model.EventTypeJinshuSentListed:
		return "sent-jinshu list"
	case model.EventTypeOwnedSpaceInspected:
		return "owned-space inspection"
	case model.EventTypeExecutionSlotAvailable:
		return "execution slot available"
	case model.EventTypeAlarmCancelled:
		return "alarm cancellation result"
	case model.EventTypeSystemNotification:
		return "system notification"
	default:
		return "event"
	}
}

// effectTypeName labels an ActionEffect's target in recall output.
func effectTypeName(t model.ActionEffectType) string {
	switch t {
	case model.ActionEffectWork:
		return "work"
	case model.ActionEffectMessage:
		return "message"
	case model.ActionEffectAlarm:
		return "alarm"
	case model.ActionEffectAlarmCancellation:
		return "cancelled alarm"
	case model.ActionEffectJinshu:
		return "jinshu"
	case model.ActionEffectSelfHeldEvent:
		return "result event"
	case model.ActionEffectWorkspace:
		return "workspace"
	case model.ActionEffectWorkControl:
		return "accepted work control"
	case model.ActionEffectPSDigest:
		return "private-space digest"
	case model.ActionEffectMemo:
		return "memo"
	default:
		return "unknown"
	}
}

// effectTargetIDName gives a result reference the identifier expected by a
// follow-up recall tool instead of exposing an ambiguous generic effect_id.
func effectTargetIDName(t model.ActionEffectType) string {
	switch t {
	case model.ActionEffectWork, model.ActionEffectWorkControl:
		return "work_id"
	case model.ActionEffectMessage:
		return "message_id"
	case model.ActionEffectAlarm, model.ActionEffectAlarmCancellation:
		return "alarm_id"
	case model.ActionEffectJinshu:
		return "jinshu_id"
	case model.ActionEffectSelfHeldEvent:
		return "event_id"
	case model.ActionEffectWorkspace:
		return "workspace_id"
	case model.ActionEffectPSDigest:
		return "ps_digest_id"
	case model.ActionEffectMemo:
		return "memo_id"
	default:
		return "record_id"
	}
}

// handoffStatusName renders a Focus handoff's persisted status in recall output.
func handoffStatusName(s model.FocusHandoffStatus) string {
	switch s {
	case model.FocusHandoffCompleted:
		return "completed"
	case model.FocusHandoffFailed:
		return "failed"
	case model.FocusHandoffCancelled:
		return "cancelled"
	case model.FocusHandoffInterrupted:
		return "interrupted"
	case model.FocusHandoffPaused:
		return "paused"
	default:
		return "unknown"
	}
}

// alarmCancellationText presents a persisted outcome consistently in recall
// and daily experience. An attempt is distinct from an actual state change.
func alarmCancellationText(event model.Event) (string, error) {
	var payload struct {
		AlarmID int64
		Outcome model.AlarmCancellationOutcome
		Error   string
	}
	if err := json.Unmarshal([]byte(event.PayloadJSON), &payload); err != nil {
		return "", fmt.Errorf("decode alarm cancellation event %d: %w", event.ID, err)
	}
	return fmt.Sprintf("Alarm cancellation result (alarm_id=%d): %s. %s", payload.AlarmID, payload.Outcome.Label(), payload.Error), nil
}
