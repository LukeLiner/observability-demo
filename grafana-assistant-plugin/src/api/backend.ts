import { getBackendSrv } from '@grafana/runtime';
import { lastValueFrom } from 'rxjs';

import { ChatResponse, ChatStreamEvent, HistoryMessage, MCPToolCatalog, PluginConfig } from '../types';

const PLUGIN_ID = 'zicode-grafana-assistant-app';

function resourceUrl(path: string): string {
  return `api/plugins/${PLUGIN_ID}/resources/${path}`;
}

/** Send a prompt to the ZCode agent and get a single-turn response. */
export async function sendChat(
  prompt: string,
  model?: string,
  mode?: string,
  history?: HistoryMessage[]
): Promise<ChatResponse> {
  const resp = await lastValueFrom(
    getBackendSrv().fetch<ChatResponse>({
      url: resourceUrl('api/chat'),
      method: 'POST',
      data: { prompt, model, mode, history },
    })
  );
  return resp.data;
}

/**
 * Stream a prompt to the ZCode agent and receive incremental Server-Sent Event
 * frames. Uses native fetch so the response body can be read as a ReadableStream.
 */
export async function streamChat(
  prompt: string,
  model: string | undefined,
  mode: string | undefined,
  history: HistoryMessage[] | undefined,
  onEvent: (ev: ChatStreamEvent) => void,
  signal?: AbortSignal
): Promise<void> {
  const resp = await fetch(resourceUrl('api/chat/stream'), {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    credentials: 'same-origin',
    body: JSON.stringify({ prompt, model, mode, history }),
    signal,
  });

  if (!resp.ok) {
    const text = await resp.text().catch(() => '');
    throw new Error(`HTTP ${resp.status}: ${text || resp.statusText}`);
  }
  if (!resp.body) {
    throw new Error('streaming response body is unavailable');
  }

  const reader = resp.body.getReader();
  const decoder = new TextDecoder('utf-8');
  let buffer = '';

  const parseFrame = (frame: string) => {
    for (const line of frame.split('\n')) {
      if (!line.startsWith('data:')) {
        continue;
      }
      const payload = line.slice(5).trim();
      if (!payload) {
        continue;
      }
      try {
        onEvent(JSON.parse(payload) as ChatStreamEvent);
      } catch {
        // ignore malformed frames
      }
    }
  };

  while (true) {
    const { done, value } = await reader.read();
    if (done) {
      break;
    }
    buffer += decoder.decode(value, { stream: true });
    let idx = buffer.indexOf('\n\n');
    while (idx >= 0) {
      const frame = buffer.slice(0, idx);
      buffer = buffer.slice(idx + 2);
      parseFrame(frame);
      idx = buffer.indexOf('\n\n');
    }
  }

  buffer += decoder.decode(); // flush decoder state
  if (buffer.trim()) {
    parseFrame(buffer);
  }
}

/** Fetch the effective (sanitized) plugin configuration. */
export async function getConfig(): Promise<PluginConfig> {
  const resp = await lastValueFrom(
    getBackendSrv().fetch<PluginConfig>({
      url: resourceUrl('api/config'),
      method: 'GET',
    })
  );
  return resp.data;
}

/** Fetch the configured MCP servers and expected Grafana MCP tools. */
export async function getMCPTools(): Promise<MCPToolCatalog> {
  const resp = await lastValueFrom(
    getBackendSrv().fetch<MCPToolCatalog>({
      url: resourceUrl('api/mcp/tools'),
      method: 'GET',
    })
  );
  return resp.data;
}
