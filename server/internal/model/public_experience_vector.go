package model

import "time"

// PublicExperienceVector stores the vector for one configuration and business source.
type PublicExperienceVector struct {
	EmbeddingConfigID int64     `gorm:"primaryKey;autoIncrement:false;not null;default:0" json:"-"`
	SourceFingerprint string    `gorm:"type:text;not null;default:''" json:"-"`
	ExperienceID      int64     `gorm:"primaryKey;autoIncrement:false;not null;column:experience_id" json:"experience_id"`
	Embedding         []byte    `gorm:"not null;type:blob" json:"embedding"` // float32 little-endian
	CreatedAt         time.Time `gorm:"not null;autoCreateTime" json:"created_at"`
}

// TableName returns the database table name for PublicExperienceVector.
func (PublicExperienceVector) TableName() string { return "public_experience_vectors" }
