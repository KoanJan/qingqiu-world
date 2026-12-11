package model

// EmbeddingSettings has one row, with ID 1. ActiveConfigID names a published
// vector generation. LegacyConfigID serves namespace zero until first publication.
type EmbeddingSettings struct {
	ID                 int64 `gorm:"primaryKey;autoIncrement:false"`
	ActiveConfigID     int64 `gorm:"not null"`
	LegacyConfigID     int64 `gorm:"not null"`
	ActiveSwitchTaskID int64 `gorm:"not null"`
}

// ServingConfigID identifies the configuration whose connection handles requests.
func (s EmbeddingSettings) ServingConfigID() int64 {
	if s.ActiveConfigID != 0 {
		return s.ActiveConfigID
	}
	return s.LegacyConfigID
}

type EmbeddingSwitchPhase int

const (
	EmbeddingBuilding EmbeddingSwitchPhase = iota + 1
	EmbeddingFailed
	EmbeddingCancelling
	EmbeddingCleaning
	EmbeddingDone
	EmbeddingCancelled
)

type EmbeddingSwitchTask struct {
	ID                int64                `gorm:"primaryKey;autoIncrement"`
	FromConfigID      int64                `gorm:"not null"`
	TargetConfigID    int64                `gorm:"not null"`
	Phase             EmbeddingSwitchPhase `gorm:"not null"`
	CleanupMainIndex  int                  `gorm:"not null"`
	CleanupKBUpperID  int64                `gorm:"not null"`
	CleanupKBCursorID int64                `gorm:"not null"`
	Error             EmbeddingError       `gorm:"embedded;embeddedPrefix:error_"`
	ErrorItemID       int64                `gorm:"not null"`
}

// EmbeddingSwitchStatus is the committed status snapshot exposed to clients.
type EmbeddingSwitchStatus struct {
	ActiveConfigID int64                `json:"active_config_id"`
	LegacyServing  bool                 `json:"legacy_serving,omitempty"`
	TaskID         int64                `json:"task_id,omitempty"`
	TargetConfigID int64                `json:"target_config_id,omitempty"`
	Phase          EmbeddingSwitchPhase `json:"phase,omitempty"`
	Enumerating    bool                 `json:"enumerating"`
	Total          int64                `json:"total"`
	Completed      int64                `json:"completed"`
	ErrorStatus    int                  `json:"error_status,omitempty"`
	ErrorMessage   string               `json:"error_message,omitempty"`
}

type EmbeddingSourceKind int

const (
	EmbeddingEvent EmbeddingSourceKind = iota + 1
	EmbeddingDailyMemory
	EmbeddingCognitiveMemory
	EmbeddingAgentExperience
	EmbeddingPublicExperience
	EmbeddingKBChunk
	EmbeddingKBDeleted
)

type EmbeddingRebuildScan struct {
	TaskID     int64               `gorm:"primaryKey;autoIncrement:false;not null"`
	SourceKind EmbeddingSourceKind `gorm:"primaryKey;autoIncrement:false;not null"`
	UpperID    int64               `gorm:"not null"`
	CursorID   int64               `gorm:"not null"`
}

type EmbeddingItemState int

const (
	EmbeddingPending EmbeddingItemState = iota + 1
	EmbeddingRunning
	EmbeddingItemDone
	EmbeddingItemFailed
)

type EmbeddingRebuildAction int

const (
	EmbeddingGenerate EmbeddingRebuildAction = iota + 1
	EmbeddingRemove
)

type EmbeddingRebuildItem struct {
	ID            int64                  `gorm:"primaryKey;autoIncrement;index:idx_embedding_item_state,priority:3"`
	TaskID        int64                  `gorm:"not null;uniqueIndex:idx_embedding_item_source,priority:1;index:idx_embedding_item_state,priority:1;index:idx_embedding_item_kb,priority:1"`
	SourceKind    EmbeddingSourceKind    `gorm:"not null;uniqueIndex:idx_embedding_item_source,priority:2"`
	SourceID      int64                  `gorm:"not null;uniqueIndex:idx_embedding_item_source,priority:3"`
	KBID          int64                  `gorm:"column:kb_id;not null;index:idx_embedding_item_kb,priority:2"`
	NotifyVersion int64                  `gorm:"not null"`
	Action        EmbeddingRebuildAction `gorm:"not null"`
	State         EmbeddingItemState     `gorm:"not null;index:idx_embedding_item_state,priority:2"`
}

type DailyMemoryVector struct {
	EmbeddingConfigID int64  `gorm:"primaryKey;autoIncrement:false;not null"`
	DailyMemoryID     int64  `gorm:"primaryKey;autoIncrement:false;not null"`
	SourceFingerprint string `gorm:"not null;type:text"`
	Embedding         []byte `gorm:"not null;type:blob"`
}

type CognitiveMemoryVector struct {
	EmbeddingConfigID int64  `gorm:"primaryKey;autoIncrement:false;not null"`
	CognitiveMemoryID int64  `gorm:"primaryKey;autoIncrement:false;not null"`
	SourceFingerprint string `gorm:"not null;type:text"`
	Embedding         []byte `gorm:"not null;type:blob"`
}

type CognitiveMemoryVersionVector struct {
	EmbeddingConfigID        int64  `gorm:"primaryKey;autoIncrement:false;not null"`
	CognitiveMemoryVersionID int64  `gorm:"primaryKey;autoIncrement:false;not null"`
	SourceFingerprint        string `gorm:"not null;type:text"`
	Embedding                []byte `gorm:"not null;type:blob"`
}
