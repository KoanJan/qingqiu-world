package model

import "time"

// EventVector stores the vector for one configuration and business source.
type EventVector struct {
	EmbeddingConfigID int64     `gorm:"primaryKey;autoIncrement:false;not null;default:0" json:"-"`
	SourceFingerprint string    `gorm:"type:text;not null;default:''" json:"-"`
	EventID           int64     `gorm:"primaryKey;autoIncrement:false;not null;column:event_id" json:"event_id"`
	Embedding         []byte    `gorm:"not null;type:blob" json:"embedding"`
	CreatedAt         time.Time `gorm:"not null;autoCreateTime" json:"created_at"`
}

// TableName returns the database table name for EventVector.
func (EventVector) TableName() string { return "event_vectors" }
