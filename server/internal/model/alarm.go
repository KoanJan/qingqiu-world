package model

import "time"

// AlarmStatus is the committed lifecycle state, independent of perception.
type AlarmStatus int

const (
	AlarmStatusPending   AlarmStatus = 0
	AlarmStatusTriggered AlarmStatus = 1
	AlarmStatusCancelled AlarmStatus = -1
)

// Alarm is an owned reminder. Its creating Action is recorded by ActionEffect.
type Alarm struct {
	ID        int64       `gorm:"primaryKey;autoIncrement" json:"id"`
	PersonID  int64       `gorm:"not null;index:idx_alarm_person_status" json:"person_id"`
	TriggerAt time.Time   `gorm:"not null;index:idx_alarm_trigger" json:"trigger_at"`
	Reminder  string      `gorm:"type:text;not null" json:"reminder"`
	Status    AlarmStatus `gorm:"not null;default:0;index:idx_alarm_person_status" json:"status"`
	CreatedAt time.Time   `gorm:"not null;autoCreateTime" json:"created_at"`
	UpdatedAt time.Time   `gorm:"not null;autoUpdateTime" json:"updated_at"`
}

func (Alarm) TableName() string { return "alarms" }

// AlarmCancellationOutcome distinguishes a new effect from an existing state.
type AlarmCancellationOutcome int

const (
	AlarmCancellationSucceeded AlarmCancellationOutcome = iota + 1
	AlarmCancellationAlreadyCancelled
	AlarmCancellationAlreadyTriggered
	AlarmCancellationFailed
)

// Label states the observed cancellation outcome without inferring a new effect.
func (o AlarmCancellationOutcome) Label() string {
	switch o {
	case AlarmCancellationSucceeded:
		return "cancelled by this action"
	case AlarmCancellationAlreadyCancelled:
		return "already cancelled"
	case AlarmCancellationAlreadyTriggered:
		return "already triggered"
	case AlarmCancellationFailed:
		return "failed"
	default:
		return "unknown cancellation outcome"
	}
}
