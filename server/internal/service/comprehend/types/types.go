// Package types defines the shared data types of the comprehend domain.
//
// These types form the contract between the comprehend router (the parent
// package) and its event-type-specific sub-packages (for example, chat). They
// live in a separate leaf package so both the router and the sub-packages can
// reference them without creating an import cycle.
package types

import "time"

// ComprehensionType identifies which event-type-specific comprehension a
// Comprehension holds.
type ComprehensionType int

const (
	// ComprehensionTypeNone marks a comprehension for an event that carries
	// no cognitive content to interpret (scheduled alarm, alarm creation,
	// group-chat membership change, system notification). It is the zero
	// value: a zero-value Comprehension therefore means "nothing was
	// comprehended", never an error. The event description is used as-is and
	// no LLM pass is performed.
	ComprehensionTypeNone ComprehensionType = iota
	// ComprehensionTypeChat marks a private chat message comprehension.
	ComprehensionTypeChat
	// ComprehensionTypeBiography marks a biography event comprehension. A
	// biography is the agent's own origin record, so its comprehension is
	// non-LLM: the event description is the record itself, with no extra
	// payload.
	ComprehensionTypeBiography
	// ComprehensionTypeWorkCompleted marks a work-completed event
	// comprehension. Work completion is the agent's own execution result,
	// so its comprehension is non-LLM: the event description (guidance plus
	// status) is the understanding itself, with no extra payload.
	ComprehensionTypeWorkCompleted
)

// Comprehension is the unified result of the comprehension phase. It carries
// the event description plus the event-type-specific payload selected by Type.
type Comprehension struct {
	// Type selects the payload field that holds the comprehension result.
	Type ComprehensionType
	// EventDescription is the natural-language description of the incoming
	// event, shared across all event types.
	EventDescription string
	// Chat holds the chat-specific comprehension when Type is
	// ComprehensionTypeChat; nil otherwise.
	Chat *ChatComprehension
}

// ChatComprehension holds the outcome of the comprehension phase.
// It represents the agent's understanding of the incoming event,
// including what the other party means and what information is relevant.
//
// Comprehend only collects information — it does not make judgments.
type ChatComprehension struct {
	// ReadMessageRange is the accepted message-ID interval for this batch.
	ReadMessageRange [2]int64
	// ReadMessageIDs is the exact batch used in this comprehension, not an
	// inferred continuous range in the global message ID sequence.
	ReadMessageIDs []int64
	// HistorySearch carries lexical hints, not pre-read chat history.
	HistorySearch *HistorySearch
	// KBRetrieval carries independent knowledge-base lookup context.
	KBRetrieval *KBRetrieval

	// Narrative is the cached background of this conversation, when available.
	// It is an interpretation of older messages, not a record of recent speech.
	Narrative string
	// RecentMessages preserves observed speech in this conversation so Decide
	// can resolve references that the current message alone cannot identify.
	RecentMessages []ConversationMessage
}

// HistorySearch carries lexical hints to Chat after its target session is known.
type HistorySearch struct {
	// Keywords are applied only after Chat chooses its target session.
	Keywords []string
}

// KBRetrieval describes a KB investigation suggested during comprehension.
// Segments is populated only by legacy/direct retrieval paths; Focus-owned KB
// work uses Query and KnowledgeBaseIDs to decide whether to start a Focus.
type KBRetrieval struct {
	Query            string
	KnowledgeBaseIDs []int64
	Segments         []Segment
}

// ConversationMessage is a domain-level message used during comprehension.
type ConversationMessage struct {
	ID         int64
	PersonID   int64
	PersonName string
	Content    string
	CreatedAt  time.Time
	// OwnAction is the agent's recorded intention when it sent this message.
	// It is absent for other people's messages and for legacy messages without
	// a recorded Chat action.
	OwnAction *MessageActionContext
}

// MessageActionContext describes the agent's own action at the time of speech.
// It is historical context, not a current instruction or a claim about how
// the other person interpreted the message.
type MessageActionContext struct {
	Background string
	Reason     string
	Guidance   string
}

// SessionInfo holds session-level parameters needed for comprehension.
// These are loaded once from the database and passed to Comprehend
// to avoid repeated queries.
type SessionInfo struct {
	SessionID    int64
	MessageCount int64
	WindowSize   int
	// AuthorizedKBs lists the knowledge bases the agent is granted to access,
	// loaded from kb_access at session-build time. It is both the LLM's
	// decision input (which KBs may be searched) and the enforcement set for
	// retrieval (only granted KBs can actually be searched).
	AuthorizedKBs []KBDescriptor
}

// KBDescriptor is the minimal knowledge-base metadata used by the
// comprehension phase: the authorized-KB inventory injected into the
// retrieval-decision prompt and the allowed set for search validation.
type KBDescriptor struct {
	ID          int64
	Name        string
	Description string
}

// Segment source constants.
const (
	SourceChatHistory = iota + 1
	SourceKnowledgeBase
)

// Segment represents a retrieved context segment used in prompt assembly.
// MessageID is set for chat-history segments so the memory system can
// locate the corresponding observation and apply a retrieval hit.
type Segment struct {
	MessageID int64  `json:"message_id"`
	Content   string `json:"content"`
	Source    int    `json:"source"`
}
