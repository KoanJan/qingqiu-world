package chat

import "qingqiu-world-server/internal/model"

// TriggerType identifies the trigger source that caused the chat pipeline to run.
type TriggerType int

const (
	// TriggerNone indicates no specific trigger — the agent is initiating
	// a conversation autonomously (e.g., heartbeat-triggered Chat in a new session).
	TriggerNone TriggerType = iota
	// TriggerMessage indicates the pipeline was triggered by a normal chat message.
	TriggerMessage
)

// Trigger unifies the trigger source for the chat pipeline, replacing the
// former split between triggerMessage (a raw DB row) and triggerOverride
// (a supplementary struct). The Type field determines which sub-struct is
// populated; callers build the Trigger with the information they have, and
// loadMessages fills in DB-loaded data (original message content, etc.).
type Trigger struct {
	Type    TriggerType
	Message *model.Message // non-nil for TriggerMessage
}
