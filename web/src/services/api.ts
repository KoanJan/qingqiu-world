import axios from 'axios';
import { logger } from '../logger';
import type { Session, Message, LLMConfig, EmbeddingConfig, EmbeddingSwitchStatus, Agent, AgentBrief, SearchConfig, KnowledgeBase, Document, SearchResult, SessionAgentStatus, UserProfile, SystemLLMConfig, PublicExperience, UploadedSkill, ActivityPage, ActivityAgent, ActivityWorkspacePage, ActivityWorkPage, Jinshu, KBAccessPerson, TTSProviderDefinition, TTSRenderer, TTSRendererDetail, AgentVoice } from '../types';

declare global {
  interface Window {
    electronAPI?: {
      getServerPort: () => Promise<number>;
      getAppVersion: () => Promise<string>;
      isPackaged: () => Promise<boolean>;
      getPlatform: () => Promise<string>;
      openPath: (filePath: string) => Promise<string>;
      onBackendStatus: (callback: (status: string) => void) => () => void;
      onBackendError: (callback: (error: string) => void) => () => void;
    };
  }
}

const DEFAULT_PORT = 8000;
const SERVER_HOST = '127.0.0.1';

let resolvedPort: number | null = null;
let portPromise: Promise<number> | null = null;

function resolvePort(): Promise<number> {
  if (resolvedPort !== null) return Promise.resolve(resolvedPort);
  if (portPromise) return portPromise;

  const requestedPort = (async () => {
    try {
      const hasApi = !!window.electronAPI;
      logger.debug('[api] electronAPI available:', hasApi);
      const port = await window.electronAPI?.getServerPort();
      logger.debug('[api] got port from IPC:', port);
      if (port && port > 0) {
        logger.info('[api] resolved dynamic port:', port);
        return port;
      }
    } catch (err) {
      logger.warn('[api] getServerPort failed (non-Electron env?):', err);
    }
    // Non-Electron (browser/Docker): use relative URLs, let the serving host proxy /api.
    // Dev mode relies on Vite proxy; Docker uses nginx reverse proxy.
    logger.info('[api] using relative API path (non-Electron)');
    return -1;
  })();

  portPromise = requestedPort;
  void requestedPort.then((port) => {
    if (portPromise === requestedPort) resolvedPort = port;
  });
  return requestedPort;
}

// Build base URL from resolved port (or default if not yet resolved).
function buildBaseUrl(): string {
  const port = resolvedPort ?? DEFAULT_PORT;
  if (port === -1) return '';
  return `http://${SERVER_HOST}:${port}`;
}

// Static base URL for axios instance creation (before port resolution).
const API_BASE_URL = `${buildBaseUrl()}/api`;

/** Returns the dynamic API base URL reflecting the resolved port. */
export function getDynamicApiBaseUrl(): string {
  return `${buildBaseUrl()}/api`;
}

/** Returns the dynamic server base URL reflecting the resolved port. */
export function getDynamicServerBaseUrl(): string {
  return buildBaseUrl();
}

const api = axios.create({
  baseURL: API_BASE_URL,
  headers: {
    'Content-Type': 'application/json',
  },
});

api.interceptors.request.use(async (config) => {
  const port = await resolvePort();
  if (port === -1) {
    // Non-Electron: use relative path, browser resolves to current origin
    config.baseURL = '/api';
  } else {
    config.baseURL = `http://${SERVER_HOST}:${port}/api`;
  }
  return config;
});

// Response envelope matching the backend response package.
interface ApiEnvelope<T = unknown> {
  code: number;
  message: string;
  data?: T;
}

// API_BUSINESS_CODE mirrors the backend's transport-independent response
// envelope codes. Feature code must distinguish expected business absence from
// transport and server failures instead of treating every rejection as missing.
export const API_BUSINESS_CODE = {
  SUCCESS: 0,
  BAD_REQUEST: 1,
  NOT_FOUND: 2,
  INTERNAL_ERROR: 3,
} as const;

// Response interceptor: unwrap the backend business-code envelope.
// Frontend code continues to access response.data as the real payload.
// Business errors (code !== 0) are turned into rejected promises so
// existing .catch() handlers work as before.
api.interceptors.response.use(
  (response) => {
    const body = response.data as ApiEnvelope;
    // Non-envelope responses (e.g. SSE streams) pass through unchanged.
    if (typeof body?.code !== 'number') return response;

    if (body.code === API_BUSINESS_CODE.SUCCESS) {
      response.data = body.data;
      return response;
    }

    // Business error — reject with a structure compatible with
    // existing error.response.data.detail access patterns.
    const err = new Error(body.message) as Error & {
      response?: { data: { detail: string; message: string } };
      code?: number;
    };
    err.response = { data: { detail: body.message, message: body.message } };
    err.code = body.code;
    return Promise.reject(err);
  },
  (error) => Promise.reject(error),
);

export async function initApiClient(refreshPort = false): Promise<number> {
  if (refreshPort) {
    resolvedPort = null;
    portPromise = null;
  }
  return resolvePort();
}

/** API client for session CRUD operations. */
export const sessionApi = {
  list: () => api.get<Session[]>('/sessions'),
  get: (id: number) => api.get<Session>(`/sessions/${id}`),
  markRead: (id: number) => api.post(`/sessions/${id}/read`),
  create: (data: Partial<Session>) => api.post<Session>('/sessions', data),
  update: (id: number, data: Partial<Session>) => api.put<Session>(`/sessions/${id}`, data),
  delete: (id: number) => api.delete(`/sessions/${id}`),
};

/** Read-only Focus activity browser, independent of conversation state. */
export const activityApi = {
  listAgents: () => api.get<ActivityAgent[]>('/activity/agents'),
  listWorkspaces: (agentId: number, page = 1) =>
    api.get<ActivityWorkspacePage>(`/activity/agents/${agentId}/workspaces`, { params: { page } }),
  listWorks: (agentId: number, workspaceId: number, beforeWorkId?: number) =>
    api.get<ActivityWorkPage>(`/activity/agents/${agentId}/workspaces/${workspaceId}/works`, {
      params: beforeWorkId ? { before_work_id: beforeWorkId } : undefined,
    }),
  getWorkActivities: (agentId: number, workId: number, beforeInteractionId?: number, afterInteractionId?: number) =>
    api.get<ActivityPage>(`/activity/agents/${agentId}/works/${workId}/activities`, {
      params: beforeInteractionId ? { before_interaction_id: beforeInteractionId }
        : afterInteractionId ? { after_interaction_id: afterInteractionId } : undefined,
    }),
};

/** API client for jinshu (锦书) sent/received records. */
export const jinshuApi = {
  listSent: () => api.get<Jinshu[]>('/jinshus/sent'),
  listReceived: () => api.get<Jinshu[]>('/jinshus/received'),
  send: (data: { to_person_id: number; topic: string; description?: string; files: File[] }) => {
    const formData = new FormData();
    formData.append('to_person_id', String(data.to_person_id));
    formData.append('topic', data.topic);
    if (data.description) formData.append('description', data.description);
    data.files.forEach((file) => formData.append('files', file));
    return api.post<Jinshu>('/jinshus', formData, {
      headers: { 'Content-Type': 'multipart/form-data' },
    });
  },
  markRead: (id: number) =>
    api.post<{ id: number; is_read: boolean }>(`/jinshus/${id}/read`),
  getFileUrl: (id: number, path: string) =>
    `${getDynamicServerBaseUrl()}/api/jinshus/${id}/file?path=${encodeURIComponent(path)}`,
};

/** API client for message operations. */
export const messageApi = {
  list: (sessionId: number) => api.get<Message[]>(`/messages/${sessionId}`),
  // The server may wait for one on-demand render before returning audio.
  getSpeech: (messageId: number) => api.get<Blob>(`/messages/${messageId}/speech`, {
    responseType: 'blob',
    timeout: 25_000,
  }),
  send: (sessionId: number, content: string) =>
      api.post<{message_id: number}>(`/chat/send/${sessionId}?message=${encodeURIComponent(content)}`),
  createAndSend: (content: string, agentId?: number, title?: string) =>
    api.post<{session_id: number, message_id: number}>(`/chat/new?message=${encodeURIComponent(content)}${agentId ? `&agent_id=${agentId}` : ''}${title ? `&title=${encodeURIComponent(title)}` : ''}`),
};

/** API client for LLM configuration management. */
export const llmConfigApi = {
  list: () => api.get<LLMConfig[]>('/llm-configs'),
  get: (id: number) => api.get<LLMConfig>(`/llm-configs/${id}`),
  create: (data: Partial<LLMConfig>) => api.post<LLMConfig>('/llm-configs', data),
  update: (id: number, data: Partial<LLMConfig>) => api.put<LLMConfig>(`/llm-configs/${id}`, data),
  probe: (id: number) => api.post<LLMConfig>(`/llm-configs/${id}/probe`),
  delete: (id: number) => api.delete(`/llm-configs/${id}`),
};

/** API client for the provider-schema-driven TTS renderer configuration. */
export const ttsRendererApi = {
  listProviders: () => api.get<TTSProviderDefinition[]>('/tts-providers'),
  list: () => api.get<TTSRenderer[]>('/tts-renderers'),
  get: (id: number) => api.get<TTSRendererDetail>(`/tts-renderers/${id}`),
  create: (data: {
    name: string;
    provider: number;
    connection_config: Record<string, unknown>;
    description?: string;
  }) => api.post<TTSRenderer>('/tts-renderers', data),
  update: (id: number, data: {
    name: string;
    connection_config: Record<string, unknown>;
    description?: string;
  }) => api.put<TTSRenderer>(`/tts-renderers/${id}`, data),
  delete: (id: number) => api.delete(`/tts-renderers/${id}`),
};

/** API client for the canonical voice binding of an Agent. */
export const agentVoiceApi = {
  get: (personID: number) => api.get<AgentVoice>(`/agent-voices/agent/${personID}`),
  // Scalar fields are declarative. Omitting sampleAudio alone preserves the
  // current immutable audio file.
  save: (data: {
    personID: number;
    ttsRendererID: number;
    termsConfirmed: boolean;
    sampleLocale: string;
    sampleTranscript: string;
    sampleAudio?: File;
  }) => {
    const formData = new FormData();
    formData.append('tts_renderer_id', String(data.ttsRendererID));
    formData.append('terms_confirmed', String(data.termsConfirmed));
    formData.append('sample_locale', data.sampleLocale);
    formData.append('sample_transcript', data.sampleTranscript);
    if (data.sampleAudio) {
      formData.append('sample_audio', data.sampleAudio);
    }
    return api.put<AgentVoice>(`/agent-voices/agent/${data.personID}`, formData, { headers: { 'Content-Type': 'multipart/form-data' } });
  },
};

/** API client for embedding configuration. */
export const embeddingConfigApi = {
  list: () => api.get<EmbeddingConfig[]>('/embedding-configs'),
  status: () => api.get<EmbeddingSwitchStatus>('/embedding-configs/status'),
  create: (data: Partial<EmbeddingConfig>) => api.post<EmbeddingConfig>('/embedding-configs', data),
  update: (id: number, data: Partial<EmbeddingConfig>) => api.put<EmbeddingConfig>(`/embedding-configs/${id}`, data),
  updateBatchSize: (id: number, batchSize: number) => api.patch<EmbeddingConfig>(`/embedding-configs/${id}`, { batch_size: batchSize }),
  probe: (id: number) => api.post<EmbeddingConfig>(`/embedding-configs/${id}/probe`),
  activate: (id: number) => api.post(`/embedding-configs/${id}/activate`),
  delete: (id: number) => api.delete(`/embedding-configs/${id}`),
  control: (task: number, action: 'retry' | 'cancel') => api.post(`/embedding-switch/${task}/${action}`),
};

/** API client for agent CRUD operations. */
export const agentApi = {
  list: () => api.get<Agent[]>('/agents'),
  listWithEnergy: () => api.get<AgentBrief[]>('/agents/with-energy'),
  get: (id: number) => api.get<Agent>(`/agents/${id}`),
  create: (data: Partial<Agent>) => api.post<Agent>('/agents', data),
  update: (id: number, data: Partial<Agent>) => api.put<Agent>(`/agents/${id}`, data),
  delete: (id: number) => api.delete(`/agents/${id}`),
};

/** API client for search configuration. */
export const searchConfigApi = {
  get: () => api.get<SearchConfig>('/search-config'),
  update: (data: Partial<SearchConfig>) => api.put<SearchConfig>('/search-config', data),
};

/** API client for user profile management. */
export const userProfileApi = {
  get: () => api.get<UserProfile>('/user-profile'),
  upsert: (data: { name: string; bio?: string }) => api.put<UserProfile>('/user-profile', data),
};

/** API client for person identity retrieval. */
export const personApi = {
  me: () => api.get<{ id: number; name: string; type: number }>('/persons/me'),
};

/** API client for file upload operations. */
export const uploadApi = {
  uploadAvatar: (file: File) => {
    const formData = new FormData();
    formData.append('file', file);
    return api.post<{ filename: string }>('/uploads/avatar', formData, {
      headers: { 'Content-Type': 'multipart/form-data' },
    });
  },
};

/** API client for chat and agent status operations. */
export const chatApi = {
  getSessionAgents: (sessionId: number) =>
    api.get<SessionAgentStatus[]>(`/chat/agents/${sessionId}`),
};

/** Returns the full avatar URL for the given avatar filename. */
export const getAvatarUrl = (avatar: string) => {
  if (!avatar) return '';
  return `${getDynamicServerBaseUrl()}/avatars/${avatar}`;
};

/** API client for application version retrieval. */
export const versionApi = {
  get: () => api.get<{ version: string }>('/version'),
};

/** API client for knowledge base CRUD and search operations. */
export const kbApi = {
  list: () => api.get<KnowledgeBase[]>('/kb'),
  get: (id: number) => api.get<KnowledgeBase>(`/kb/${id}`),
  create: (data: Partial<KnowledgeBase>) => api.post<KnowledgeBase>('/kb', data),
  update: (id: number, data: Partial<KnowledgeBase>) => api.put<KnowledgeBase>(`/kb/${id}`, data),
  delete: (id: number) => api.delete(`/kb/${id}`),
  listDocuments: (kbId: number) => api.get<Document[]>(`/kb/${kbId}/documents`),
  uploadDocument: (kbId: number, file: File, title?: string) => {
    const formData = new FormData();
    formData.append('file', file);
    if (title) formData.append('title', title);
    return api.post<Document>(`/kb/${kbId}/documents`, formData, {
      headers: { 'Content-Type': 'multipart/form-data' },
    });
  },
  getDocument: (kbId: number, docId: number) => api.get<Document>(`/kb/${kbId}/documents/${docId}`),
  deleteDocument: (kbId: number, docId: number) => api.delete(`/kb/${kbId}/documents/${docId}`),
  search: (kbId: number, query: string, topK?: number) =>
    api.post<SearchResult[]>(`/kb/${kbId}/search`, { query, top_k: topK }),
  searchMulti: (kbIds: number[], query: string, topK?: number) =>
    api.post<SearchResult[]>('/kb/search', { kb_ids: kbIds, query, top_k: topK }),
  // KB access grants: agents allowed to search this KB (kb_access table).
  listAccess: (kbId: number) => api.get<KBAccessPerson[]>(`/kb/${kbId}/access`),
  grantAccess: (kbId: number, personId: number) =>
    api.post<void>(`/kb/${kbId}/access`, { person_id: personId }),
  revokeAccess: (kbId: number, personId: number) =>
    api.delete<void>(`/kb/${kbId}/access/${personId}`),
};

/** API client for system-level LLM configuration. */
export const systemLLMConfigApi = {
  get: () => api.get<SystemLLMConfig>('/system-llm-config'),
  update: (data: { llm_config_id: number }) =>
    api.put<SystemLLMConfig>('/system-llm-config', data),
};

/** API client for public experience management. */
export const publicExperienceApi = {
  list: () => api.get<PublicExperience[]>('/public-experiences'),
  get: (id: number) => api.get<PublicExperience>(`/public-experiences/${id}`),
  delete: (id: number) => api.delete(`/public-experiences/${id}`),
  ingest: (data: { file_name: string; raw_content: string }) =>
    api.post<UploadedSkill>('/public-experiences/ingest', data),
  redistill: (id: number) => api.post(`/public-experiences/${id}/redistill`),
};

/** API client for uploaded skill retrieval. */
export const uploadedSkillApi = {
  get: (id: number) => api.get<UploadedSkill>(`/uploaded-skills/${id}`),
};
