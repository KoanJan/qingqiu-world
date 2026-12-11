package model

import "time"

// EmbeddingProbeStatus describes verification of the current connection parameters.
type EmbeddingProbeStatus int

const (
	EmbeddingUnprobed EmbeddingProbeStatus = iota + 1
	EmbeddingProbePassed
	EmbeddingProbeFailed
)

// EmbeddingError stores either an unmodified upstream response or a local error.
type EmbeddingError struct {
	Status  int    `gorm:"not null;default:0" json:"status"`
	Body    []byte `gorm:"type:blob;not null;default:''" json:"-"`
	Message string `gorm:"type:text;not null;default:''" json:"message"`
}

// EmbeddingConfig stores one provider configuration. Accepting a switch freezes
// its identity fields. BatchSize controls how many inputs go into one request.
type EmbeddingConfig struct {
	ID                  int64                `gorm:"primaryKey;autoIncrement;type:INTEGER PRIMARY KEY AUTOINCREMENT" json:"id"`
	Name                string               `gorm:"type:varchar(100);not null" json:"name"`
	ModelID             string               `gorm:"type:varchar(100);not null;column:model_id" json:"model_id"`
	BaseURL             string               `gorm:"type:varchar(255);not null;column:base_url" json:"base_url"`
	APIKey              string               `gorm:"type:varchar(255);not null;column:api_key" json:"api_key"`
	Description         string               `gorm:"type:text;not null;default:''" json:"description"`
	RequestedDimensions int                  `gorm:"not null;default:0" json:"requested_dimensions"`
	BatchSize           int                  `gorm:"not null;default:1" json:"batch_size"`
	EmbeddingDimension  int                  `gorm:"not null;default:0" json:"embedding_dimension"`
	ProbeStatus         EmbeddingProbeStatus `gorm:"not null;default:1" json:"probe_status"`
	ProbeError          EmbeddingError       `gorm:"embedded;embeddedPrefix:probe_error_" json:"-"`
	Frozen              bool                 `gorm:"not null;default:false" json:"frozen"`
	Deleted             bool                 `gorm:"not null;default:false" json:"-"`
	CreatedAt           time.Time            `gorm:"not null;autoCreateTime" json:"created_at"`
	UpdatedAt           time.Time            `gorm:"not null;autoUpdateTime" json:"updated_at"`
}

// TableName returns the database table name for EmbeddingConfig.
func (EmbeddingConfig) TableName() string { return "embedding_configs" }
