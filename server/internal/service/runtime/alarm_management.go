package runtime

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"qingqiu-world-server/internal/database"
	"qingqiu-world-server/internal/dops"
	applogger "qingqiu-world-server/internal/logger"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/action"
	"qingqiu-world-server/internal/service/eventqueue"
	"qingqiu-world-server/internal/service/memory"
	"qingqiu-world-server/internal/service/world"

	"gorm.io/gorm"
)

const (
	pendingAlarmDefaultPageSize = 5
	pendingAlarmMaxPageSize     = 20
)

// pendingAlarmListArgs belongs to a current resource read, not historical
// recall. Only pending alarms are exposed, so cancelled ones disappear here.
type pendingAlarmListArgs struct {
	Page     int `json:"page"`
	PageSize int `json:"page_size"`
}

type pendingAlarmView struct {
	AlarmID   int64     `json:"alarm_id"`
	TriggerAt time.Time `json:"trigger_at"`
	Reminder  string    `json:"reminder"`
	CreatedAt time.Time `json:"created_at"`
}

// executePendingAlarmList reads only the caller's still-pending alarms. It
// never infers equivalence between alarm messages or changes their state.
func executePendingAlarmList(personID int64, arguments string) (string, error) {
	if personID <= 0 {
		return "", errors.New("pending alarms require a positive owner")
	}
	var args pendingAlarmListArgs
	decoder := json.NewDecoder(strings.NewReader(arguments))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&args); err != nil {
		return "", fmt.Errorf("invalid pending-alarm arguments: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return "", errors.New("pending-alarm arguments contain trailing JSON")
	}
	if args.Page < 0 || args.PageSize < 0 || args.PageSize > pendingAlarmMaxPageSize {
		return "", fmt.Errorf("pending-alarm page must be nonnegative and page_size at most %d", pendingAlarmMaxPageSize)
	}
	page, pageSize := args.Page, args.PageSize
	if page == 0 {
		page = 1
	}
	if pageSize == 0 {
		pageSize = pendingAlarmDefaultPageSize
	}
	if page > int(^uint(0)>>1)/pageSize {
		return "", errors.New("pending-alarm page is too large")
	}
	var rows []model.Alarm
	if err := database.DB.Where("person_id = ? AND status = ?", personID, model.AlarmStatusPending).
		Order("trigger_at, id").Offset((page - 1) * pageSize).Limit(pageSize + 1).Find(&rows).Error; err != nil {
		return "", err
	}
	hasMore := len(rows) > pageSize
	if hasMore {
		rows = rows[:pageSize]
	}
	items := make([]pendingAlarmView, 0, len(rows))
	for _, row := range rows {

		items = append(items, pendingAlarmView{AlarmID: row.ID, TriggerAt: row.TriggerAt.In(world.Timezone()), Reminder: row.Reminder, CreatedAt: row.CreatedAt.In(world.Timezone())})
	}
	returnJSON := struct {
		Items   []pendingAlarmView `json:"items"`
		Page    int                `json:"page"`
		HasMore bool               `json:"has_more"`
	}{Items: items, Page: page, HasMore: hasMore}
	encoded, err := json.Marshal(returnJSON)
	return string(encoded), err
}

// cancelAlarm commits a cancellation and its causal ActionEffect in
// one transaction. database.Init configures BEGIN IMMEDIATE, acquiring SQLite's
// write lock before reading the state shared with firing and other cancellations.
// A terminal-state outcome records no cancellation effect. Only after commit is
// the local timer cancelled, because the database controls actual delivery.
func cancelAlarm(personID, actionID, alarmID int64) error {
	if personID <= 0 || actionID <= 0 || alarmID <= 0 {
		return errors.New("cancelling an alarm requires positive owner, action, and alarm IDs")
	}
	var resultEventID int64
	err := database.DB.Transaction(func(tx *gorm.DB) error {
		if err := dops.RequireActivePersonTx(tx, personID); err != nil {
			return err
		}
		var source model.Action
		if err := tx.Table("actions AS a").Select("a.*").
			Joins("JOIN decisions AS d ON d.id = a.decision_id").
			Where("a.id = ? AND a.type = ? AND a.status = ? AND d.person_id = ?", actionID, model.ActionTypeCancelAlarm, model.ActionStatusInProgress, personID).
			Take(&source).Error; err != nil {
			return fmt.Errorf("no owned running cancel-alarm action %d: %w", actionID, err)
		}
		var alarm model.Alarm
		if err := tx.Where("id = ? AND person_id = ?", alarmID, personID).Take(&alarm).Error; err != nil {
			return fmt.Errorf("owned alarm unavailable: %w", err)
		}
		outcome := model.AlarmCancellationAlreadyCancelled
		switch alarm.Status {
		case model.AlarmStatusPending:
			changed := tx.Model(&model.Alarm{}).Where("id = ? AND person_id = ? AND status = ?", alarmID, personID, model.AlarmStatusPending).Update("status", model.AlarmStatusCancelled)
			if changed.Error != nil {
				return changed.Error
			}
			if changed.RowsAffected == 0 {
				// A missed conditional write is not an execution failure when the
				// authoritative row already has a terminal state.
				if err := tx.Where("id = ? AND person_id = ?", alarmID, personID).Take(&alarm).Error; err != nil {
					return fmt.Errorf("reload alarm after missed cancellation: %w", err)
				}
				switch alarm.Status {
				case model.AlarmStatusCancelled:
					outcome = model.AlarmCancellationAlreadyCancelled
				case model.AlarmStatusTriggered:
					outcome = model.AlarmCancellationAlreadyTriggered
				default:
					return fmt.Errorf("alarm %d cancellation changed no row with status %d", alarmID, alarm.Status)
				}
			} else {
				outcome = model.AlarmCancellationSucceeded
				if err := recordActionEffect(tx, actionID, model.ActionEffectAlarmCancellation, alarmID); err != nil {
					return err
				}
			}
		case model.AlarmStatusTriggered:
			outcome = model.AlarmCancellationAlreadyTriggered
		case model.AlarmStatusCancelled:
		default:
			return fmt.Errorf("unknown alarm status %d", alarm.Status)
		}
		eventID, err := memory.RecordSelfHeldEventTx(tx, model.EventTypeAlarmCancelled, &eventqueue.AlarmCancelledPayload{AlarmID: alarmID, Outcome: outcome})
		if err != nil {
			return err
		}
		resultEventID = eventID
		if err := recordActionEffect(tx, actionID, model.ActionEffectSelfHeldEvent, eventID); err != nil {
			return err
		}
		if err := eventqueue.AppendTx(tx, &eventqueue.AgentEvent{Type: eventqueue.EventTypeAlarmCancelled, EventID: eventID, Payload: &eventqueue.AlarmCancelledPayload{AlarmID: alarmID, Outcome: outcome}, TriggerAction: &eventqueue.TriggerAction{Background: source.Background, Reason: source.Reason}}, personID); err != nil {
			return err
		}

		ended := tx.Model(&model.Action{}).Where("id = ? AND status = ?", actionID, model.ActionStatusInProgress).
			Update("status", model.ActionStatusEnded)
		if ended.Error != nil {
			return ended.Error
		}
		if ended.RowsAffected != 1 {
			return fmt.Errorf("cancel-alarm action %d ended before the cancellation committed", actionID)
		}
		return nil
	})
	if err != nil {
		return err
	}
	refreshMemorySource(model.MemorySourceEvent, resultEventID)
	refreshMemorySource(model.MemorySourceAction, actionID)
	alarmRegistry.cancelOne(alarmID)
	eventqueue.Notify(personID)
	applogger.Info("alarm cancellation completed", "person_id", personID, "action_id", actionID, "alarm_id", alarmID)
	return nil
}

// handleCancelAlarm feeds the actual attempt outcome into the existing event loop.
func (r *agentRuntime) handleCancelAlarm(act action.Action) {
	if err := cancelAlarm(r.agentPersonID, act.ID, act.CancelAlarmPlan.AlarmID); err != nil {
		applogger.Error("cancel_alarm failed", "action_id", act.ID, "error", err)
		payload := &eventqueue.AlarmCancelledPayload{AlarmID: act.CancelAlarmPlan.AlarmID, Outcome: model.AlarmCancellationFailed, Error: "Cancellation could not be completed."}
		if emitErr := r.emitSelfHeldResult(eventqueue.EventTypeAlarmCancelled, model.EventTypeAlarmCancelled, 0, payload, act.ID, &eventqueue.TriggerAction{Background: act.Background, Reason: act.Reason}); emitErr != nil {
			applogger.Error("cancel_alarm outcome persistence failed", "action_id", act.ID, "error", emitErr)
			endActionLogged(act.ID, "cancel_alarm")
		}
	}
}
