export type ToolStatus = 'scheduled' | 'started' | 'progress' | 'result' | 'error';

export interface ToolCall {
  id?: string;
  name: string;
  input?: string;
  status?: ToolStatus;
  result?: string;
  error?: string;
  elapsedMs?: number;
}

export interface Artifact {
  id: string;
  name: string;
  size: number;
}

export interface ChatResponse {
  artifacts?: Artifact[];
  sessionId: string;
  response: string;
  toolCalls: ToolCall[];
  error?: string;
  durationMs?: number;
}

export interface ChatStreamEvent {
  artifacts?: Artifact[];
  type: 'delta' | 'tool' | 'done' | 'error';
  content?: string;
  toolCallId?: string;
  toolName?: string;
  toolInput?: string;
  toolStatus?: ToolStatus;
  toolResult?: string;
  toolError?: string;
  elapsedMs?: number;
  response?: string;
  error?: string;
  duration?: number;
}

export interface ChatMessage {
  artifacts?: Artifact[];
  role: 'user' | 'assistant';
  content: string;
  toolCalls?: ToolCall[];
  error?: string;
}

/** A prior conversation turn forwarded to the backend for context seeding. */
export interface HistoryMessage {
  role: 'user' | 'assistant';
  content: string;
}

export interface ChatSession {
  id: string;
  title: string;
  createdAt: number;
  updatedAt: number;
  messages: ChatMessage[];
}

export interface MCPToolCatalog {
  servers: string[];
  grafanaTools: string[];
}

export interface PluginConfig {
  zcodeCliPath: string;
  workspacePath: string;
  agentTimeoutSeconds: number;
  agentIdleTimeoutSeconds: number;
  gcxPath?: string;
  gcxOrgId?: string;
  gcxAllowlist?: string[];
  zcodeArgs?: string[];
  mode: string;
  model: string;
  provider: {
    provider: string;
    baseUrl: string;
    model: string;
  };
  /** 官方 Grafana MCP（SSE sidecar）开关，缺省 true */
  grafanaMcpEnabled?: boolean;
  /** gcx 只读 MCP 开关，缺省 false */
  gcxEnabled?: boolean;
  mcpServers: Array<{
    name: string;
    type?: string;
    command?: string;
    args?: string[];
    env?: Array<{ name: string; value: string }>;
    url?: string;
    headers?: Array<{ name: string; value: string }>;
  }>;
  skills?: Array<{
    name: string;
    description?: string;
    instructions: string;
  }>;
}
