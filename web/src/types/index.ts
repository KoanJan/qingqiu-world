export interface SessionParticipant {
  person_id: number;
  name: string;
  avatar: string;
}

export interface Session {
  id: number;
  title: string;
  agent_id: number;
  agent_name: string;
  agent_avatar: string;
  /**
   * ALL AI participants in this session. Used to render a multi-avatar
   * grid (up to 9, 九宫格) for A2A sessions and future group chats.
   * For 1v1 human-AI sessions this has exactly one entry.
   */
  participants: SessionParticipant[];
  /**
   * Whether the current user is a participant in this session.
   * When false, the session is read-only (user can view history but not send messages).
   * This reflects a relationship fact, not a permission restriction.
   */
  is_participant: boolean;
  /**
   * Whether this session has messages the current user has not yet read.
   * The frontend renders an unread badge on the session list item when true.
   */
  has_unread: boolean;
  created_at: string;
  updated_at: string | null;
}

export interface Message {
  id: number;
  session_id: number;
  person_id: number;
  content: string;
  expression_instruction: string;
  status: number;
  created_at: string;
  updated_at: string | null;
}

/** Numeric wire values mirror the backend's persisted probe state. */
export const LLMProbeStatus = {
  Unverified: 0,
  Passed: 1,
  Failed: 2,
} as const;

export type LLMProbeStatus = typeof LLMProbeStatus[keyof typeof LLMProbeStatus];

export interface LLMConfig {
  id: number;
  name: string;
  model_id: string;
  base_url: string;
  api_key: string;
  description: string;
  probe: {
    status: LLMProbeStatus;
    required_tools: { ok: boolean; error?: string };
    structured_output: { ok: boolean; error?: string };
    checked_at: string | null;
  };
  created_at: string;
  updated_at: string | null;
}

/** A provider-declared JSON Schema used to configure a TTS renderer. */
export interface TTSProviderDefinition {
  provider: number;
  name: string;
  connection_config_json_schema: string;
  /** Provider-owned terms URL displayed before reference material is sent. */
  terms_url: string;
  description: string;
}

/** A user-configured TTS provider connection. Credentials are write-only. */
export interface TTSRenderer {
  id: number;
  name: string;
  provider: number;
  description: string;
  created_at: string;
  updated_at: string;
}

/** Editable renderer detail. Provider credentials remain write-only. */
export interface TTSRendererDetail extends TTSRenderer {
  connection_config: Record<string, unknown>;
  configured_secret_fields: string[];
}

/** One immutable version of an Agent's voice configuration. */
export interface AgentVoice {
  id: number;
  person_id: number;
  tts_renderer_id: number;
  sample_audio_filename: string;
  sample_transcript: string;
  sample_locale: string;
  created_at: string;
  updated_at: string;
}

export interface EmbeddingConfig {
  id: number;
  name: string;
  model_id: string;
  base_url: string;
  api_key: string;
  description: string;
  created_at: string;
  updated_at: string | null;
  requested_dimensions: number;
  batch_size: number;
  embedding_dimension: number;
  probe_status: 1 | 2 | 3;
  frozen: boolean;
  probe_error?: {
    provider_status?: number;
    provider_body?: string;
    message?: string;
  };
}

export interface EmbeddingSwitchStatus {
  active_config_id: number;
  legacy_serving?: boolean;
  target_config_id?: number;
  task_id?: number;
  phase?: 1 | 2 | 3 | 4 | 5 | 6;
  enumerating: boolean;
  completed: number;
  total: number;
  error_status?: number;
  error_message?: string;
}

export interface Agent {
  id: number;
  status: number; // 1=active, 2=deceased
  name: string;
  bio: string;
  character_settings: string;
  llm_config_id: number;
  avatar: string;
  created_at: string;
  updated_at: string | null;
}

// AgentBrief is the minimal agent representation for the sidebar agent list.
// Returned by GET /api/agents/with-energy.
export interface AgentBrief {
  id: number;
  name: string;
  bio: string;
  avatar: string;
  energy: number;
}

/** Status constant for completed messages. */
export const MESSAGE_STATUS_COMPLETED = 1;

/** Temporary session ID used before a real session is created. */
export const TEMP_SESSION_ID = -1;

/** Interaction type constant for user requests. */
export const INTERACTION_TYPE_REQUEST = 1;
/** Interaction type constant for agent responses. */
export const INTERACTION_TYPE_RESPONSE = 2;

export interface SearchConfig {
  id: number;
  provider: string;
  api_key: string;
  description: string;
  is_active: boolean;
  updated_at: string | null;
}

// Knowledge base index type constants (must match backend model.KnowledgeBaseIndexType*)
/** Flat (brute-force) index type. */
export const KB_INDEX_TYPE_FLAT = 0;
/** Switching index type. */
export const KB_INDEX_TYPE_SWITCHING = 1;
/** HNSW (Hierarchical Navigable Small World) index type. */
export const KB_INDEX_TYPE_HNSW = 2;
/** Legacy KB whose vector store must be rebuilt. */
export const KB_EMBEDDING_REBUILD_REQUIRED = 3;

export interface KnowledgeBase {
  id: number;
  name: string;
  description: string;
  /** Weight (alpha) of the BM25 keyword score in hybrid retrieval, within [0, 1]. */
  keyword_ratio: number;
  index_type: number; // 0=flat, 1=switching, 2=hnsw
  index_file_path: string;
  embedding_rebuild_status: number;
  document_count: number;
  vector_count: number;
  deleted_count: number;
  created_at: string;
  updated_at: string;
}

// KBAccessPerson is a granted agent (AI person) in the KB access list,
// matching the backend schema.KBAccessPerson.
export interface KBAccessPerson {
  id: number;
  name: string;
  avatar: string;
  created_at: string;
  updated_at: string;
}

// Document status constants (must match backend model.DocumentStatus*)
/** Document pending processing. */
export const DOC_STATUS_PENDING = 0;
/** Document currently being processed. */
export const DOC_STATUS_PROCESSING = 1;
/** Document processed and ready. */
export const DOC_STATUS_READY = 2;
/** Document processing failed. */
export const DOC_STATUS_FAILED = 3;
/** Document has been deleted. */
export const DOC_STATUS_DELETED = 4;

export interface Document {
  id: number;
  knowledge_base_id: number;
  title: string;
  source: string;
  file_path: string;
  file_size: number;
  file_type: string;
  chunk_count: number;
  status: number; // 0=pending, 1=processing, 2=ready, 3=failed, 4=deleted
  error_message: string;
  created_at: string;
  updated_at: string;
}

export interface SearchResult {
  chunk_id: number;
  document_id: number;
  document_title: string;
  content: string;
  score: number;
  knowledge_base_id: number;
}

// Participant status constants (must match backend model.ParticipantStatus*)
/** Participant is idle and waiting. */
export const PARTICIPANT_STATUS_IDLE = 0;
/** Participant is currently working. */
export const PARTICIPANT_STATUS_WORKING = 1;
/** The person's life has ended in this world. */
export const PERSON_STATUS_DECEASED = 2;

export interface SessionAgentStatus {
  agent_id: number;
  name: string;
  avatar: string;
  status: number; // 0=idle, 1=working
  life_status: number; // 1=active, 2=deceased
}

export interface UserProfile {
  id: number;
  name: string;
  bio: string;
  type: number;
  created_at: string;
  updated_at: string;
}

// SystemLLMConfig represents the singleton system-level LLM configuration
// used for host-level operations like skill ingestion.
export interface SystemLLMConfig {
  llm_config_id: number;
  name: string;
  model_id: string;
}

// PublicExperience source type constants (must match backend model.PublicExperienceSource*)
/** Source from file ingestion. */
export const PUBLIC_EXPERIENCE_SOURCE_INGESTION = 1;
/** Source from agent share. */
export const PUBLIC_EXPERIENCE_SOURCE_SHARE = 2;

// PublicExperience status constants (must match backend model.PublicExperienceStatus*)
/** Experience is being generated. */
export const PUBLIC_EXPERIENCE_STATUS_GENERATING = 1;
/** Experience is active and available. */
export const PUBLIC_EXPERIENCE_STATUS_ACTIVE = 2;
/** Experience generation encountered an error. */
export const PUBLIC_EXPERIENCE_STATUS_ERROR = 3;

export interface PublicExperience {
  id: number;
  title: string;
  description: string;
  when_to_use: string;
  guidelines: string;
  pitfalls: string;
  procedure: string;
  source_type: number; // 1=ingestion, 2=share
  source_id: number;    // uploaded_skills.id for ingestion, agent_experiences.id for share
  source_fingerprint: string;
  status: number; // 1=generating, 2=active, 3=error
  created_at: string;
  updated_at: string;
}

export interface UploadedSkill {
  id: number;
  file_name: string;
  title: string;
  raw_content: string;
  created_at: string;
}

export interface ActivityEvent {
  id: string;
  time: string;
  type: string; // "thinking" | "tool_call" | "guidance"
  content: string; // thinking/guidance text; empty for tool_call
  tool?: string;   // only for tool_call
  target?: string; // only for tool_call
  tool_params?: { query?: string; start_line?: number; max_lines?: number; start_byte_offset?: number; max_bytes?: number }; // allowlisted text tool arguments
  agent_id: number;
}

/** Historical agent identity and current Focus indicator in the Activity view. */
export interface ActivityAgent {
  id: number;
  name: string;
  avatar: string;
  status: number;
  has_active_work: boolean;
}

/** Agent-owned workspace shown in the Activity sidebar. */
export interface ActivityWorkspace {
  id: number;
  name: string;
  purpose: string;
  has_active_work: boolean;
}

/** Focus work associated with a workspace; explicit uses link to its default. */
export interface ActivityWork {
  id: number;
  description: string;
  status: number;
  created_at: string;
  updated_at: string;
  role: number;
  default_workspace_id: number;
  default_workspace_name: string;
}

export interface ActivityWorkspacePage {
  workspaces: ActivityWorkspace[];
  has_more: boolean;
}

export interface ActivityWorkPage {
  works: ActivityWork[];
  has_more: boolean;
  next_before_work_id: number;
}

/** One cursor-bounded page of chronological agent activity events. */
export interface ActivityPage {
  events: ActivityEvent[];
  has_more: boolean;
  next_before_interaction_id?: number;
  next_after_interaction_id?: number;
}

export interface JinshuFileEntry {
  name: string;
  path: string;
  local_path?: string;
  size: number;
  is_dir: boolean;
  children: JinshuFileEntry[];
}

export interface Jinshu {
  id: number;
  from_person_id: number;
  to_person_id: number;
  from_name: string;
  to_name: string;
  topic: string;
  description: string;
  is_read?: boolean;
  created_at: string;
  files: JinshuFileEntry[];
}
