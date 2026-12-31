import React, { useCallback, useEffect, useRef, useState } from 'react';
import { Alert, Badge, Button, Spinner, TextArea, useTheme2 } from '@grafana/ui';
import ReactMarkdown from 'react-markdown';
import remarkGfm from 'remark-gfm';

import { artifactUrl, getConfig, getMCPTools, sendChat, streamChat } from '../api/backend';
import { ChatMessage, ChatSession, HistoryMessage, MCPToolCatalog, PluginConfig } from '../types';

const SUGGESTIONS = [
  '列出当前所有 Dashboard 的标题和 UID，导出为 dashboards.csv 供下载',
  '帮我查询最近 1 小时 Prometheus 的错误率，并关联对应的日志和链路',
  '创建一个展示 CPU / 内存 / 请求延迟的面板 Dashboard',
  '分析当前告警，定位是哪个服务、哪段日志和哪条 trace 出了问题',
];

const TOOL_STATUS_META: Record<string, { color: 'blue' | 'green' | 'red' | 'orange'; label: string }> = {
  scheduled: { color: 'blue', label: '已调度' },
  started: { color: 'blue', label: '执行中' },
  progress: { color: 'blue', label: '执行中' },
  result: { color: 'green', label: '完成' },
  error: { color: 'red', label: '失败' },
};

const STORAGE_KEY = 'zicode-grafana-assistant:chat-sessions';

function loadSessions(): ChatSession[] {
  try {
    const raw = localStorage.getItem(STORAGE_KEY);
    if (!raw) {
      return [];
    }
    const parsed = JSON.parse(raw);
    return Array.isArray(parsed) ? (parsed as ChatSession[]) : [];
  } catch {
    return [];
  }
}

function saveSessions(sessions: ChatSession[]): void {
  try {
    localStorage.setItem(STORAGE_KEY, JSON.stringify(sessions));
  } catch {
    // 忽略序列化 / 配额异常，不影响对话主流程
  }
}

function newSessionId(): string {
  return `${Date.now()}-${Math.random().toString(36).slice(2, 8)}`;
}

function formatTime(ts: number): string {
  const diff = Date.now() - ts;
  const m = Math.floor(diff / 60000);
  if (m < 1) {
    return '刚刚';
  }
  if (m < 60) {
    return `${m} 分钟前`;
  }
  const h = Math.floor(m / 60);
  if (h < 24) {
    return `${h} 小时前`;
  }
  return `${Math.floor(h / 24)} 天前`;
}

async function copyText(text: string): Promise<boolean> {
  // 优先使用 Clipboard API（仅 HTTPS / localhost 等安全上下文可用）
  if (typeof navigator !== 'undefined' && navigator.clipboard && window.isSecureContext) {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      // 继续走 fallback
    }
  }
  // 兜底：临时 textarea + execCommand（兼容 http:// 内网 IP 等非安全上下文）
  try {
    const ta = document.createElement('textarea');
    ta.value = text;
    ta.setAttribute('readonly', '');
    ta.style.position = 'fixed';
    ta.style.left = '-9999px';
    document.body.appendChild(ta);
    ta.select();
    ta.setSelectionRange(0, text.length);
    const ok = document.execCommand('copy');
    document.body.removeChild(ta);
    return ok;
  } catch {
    return false;
  }
}

export const App: React.FC = () => {
  const theme = useTheme2();
  const [sessions, setSessions] = useState<ChatSession[]>(() => loadSessions());
  const [activeId, setActiveId] = useState<string>(() => {
    const list = loadSessions();
    if (list.length === 0) {
      return '';
    }
    // 恢复到最近活跃的会话（updatedAt 最大），而非仅数组末尾
    return list.reduce((a, b) => (b.updatedAt > a.updatedAt ? b : a)).id;
  });
  const [saveMarkdown, setSaveMarkdown] = useState(false);
  const [input, setInput] = useState('');
  // 每个会话独立的“发送中”状态，支持多会话并行互不影响
  const [pendingIds, setPendingIds] = useState<Record<string, boolean>>({});
  const [config, setConfig] = useState<PluginConfig | null>(null);
  const [catalog, setCatalog] = useState<MCPToolCatalog | null>(null);
  // 当前显示“已复制”反馈的 assistant 消息下标
  const [copiedKey, setCopiedKey] = useState<string | null>(null);
  const scrollRef = useRef<HTMLDivElement>(null);
  const pendingRef = useRef<Record<string, boolean>>({});
  const abortRef = useRef<Record<string, AbortController>>({});

  const activeSession = sessions.find((s) => s.id === activeId) ?? null;
  const messages = activeSession?.messages ?? [];
  const activePending = activeId ? !!pendingIds[activeId] : false;

  useEffect(() => {
    getConfig().then(setConfig).catch(() => setConfig(null));
    getMCPTools().then(setCatalog).catch(() => setCatalog(null));
  }, []);

  // 会话变化即持久化，切换菜单后可从 localStorage 恢复
  useEffect(() => {
    saveSessions(sessions);
  }, [sessions]);

  useEffect(() => {
    scrollRef.current?.scrollTo({ top: scrollRef.current.scrollHeight, behavior: 'smooth' });
  }, [messages, activePending]);

  const createSession = useCallback(() => {
    const session: ChatSession = {
      id: newSessionId(),
      title: '',
      createdAt: Date.now(),
      updatedAt: Date.now(),
      messages: [],
    };
    setSessions((prev) => [...prev, session]);
    setActiveId(session.id);
  }, []);

  const deleteSession = useCallback(
    (id: string) => {
      const next = sessions.filter((s) => s.id !== id);
      setSessions(next);
      if (activeId === id) {
        setActiveId(next.length > 0 ? next[next.length - 1].id : '');
      }
    },
    [sessions, activeId]
  );

  const send = useCallback(
    async (text?: string) => {
      const prompt = (text ?? input).trim();
      if (!prompt) {
        return;
      }

      // 没有活跃会话时先新建一个
      let sid = activeId;
      if (!sid) {
        const session: ChatSession = {
          id: newSessionId(),
          title: prompt.slice(0, 30),
          createdAt: Date.now(),
          updatedAt: Date.now(),
          messages: [],
        };
        sid = session.id;
        setSessions((prev) => [...prev, session]);
        setActiveId(sid);
      }

      // 同一会话正在发送则忽略；不同会话可并行进行
      if (pendingRef.current[sid]) {
        return;
      }
      pendingRef.current = { ...pendingRef.current, [sid]: true };
      setPendingIds(pendingRef.current);

      const userMsg: ChatMessage = { role: 'user', content: prompt };
      const assistantMsg: ChatMessage = { role: 'assistant', content: '' };
      setSessions((prev) =>
        prev.map((s) =>
          s.id === sid
            ? {
                ...s,
                title: s.title || prompt.slice(0, 30),
                messages: [...s.messages, userMsg, assistantMsg],
                updatedAt: Date.now(),
              }
            : s
        )
      );

      setInput('');

      // 携带当前会话已有历史（本次 prompt 之前），供后端注入会话上下文
      const history: HistoryMessage[] = messages
        .filter((m) => m.role === 'user' || m.role === 'assistant')
        .filter((m) => m.content && m.content.trim())
        .map((m) => ({ role: m.role, content: m.content }));

      // 原地更新正在流式输出的 assistant 消息（仅作用于发起时的 sid，会话间互不影响）
      const patchAssistant = (fn: (m: ChatMessage) => ChatMessage) => {
        setSessions((prev) =>
          prev.map((s) => {
            if (s.id !== sid) {
              return s;
            }
            const msgs = [...s.messages];
            const last = msgs[msgs.length - 1];
            if (last && last.role === 'assistant') {
              msgs[msgs.length - 1] = fn(last);
            }
            return { ...s, messages: msgs, updatedAt: Date.now() };
          })
        );
      };

      const controller = new AbortController();
      abortRef.current[sid] = controller;

      let received = false;
      try {
        await streamChat(prompt, undefined, undefined, history, (ev) => {
          received = true;
          if (ev.type === 'delta') {
            const chunk = ev.content ?? '';
            patchAssistant((m) => ({ ...m, content: m.content + chunk }));
          } else if (ev.type === 'tool') {
            patchAssistant((m) => {
              const calls = [...(m.toolCalls ?? [])];
              const id = ev.toolCallId;
              let idx = id ? calls.findIndex((c) => c.id === id) : -1;
              if (idx < 0) {
                idx = calls.length;
                calls.push({ id, name: ev.toolName ?? 'tool' });
              }
              const cur = calls[idx];
              calls[idx] = {
                ...cur,
                id: id ?? cur.id,
                name: ev.toolName ?? cur.name,
                status: ev.toolStatus ?? cur.status,
                ...(ev.toolInput != null ? { input: ev.toolInput } : {}),
                ...(ev.toolResult != null ? { result: ev.toolResult } : {}),
                ...(ev.toolError != null ? { error: ev.toolError } : {}),
                ...(ev.elapsedMs != null ? { elapsedMs: ev.elapsedMs } : {}),
              };
              return { ...m, toolCalls: calls };
            });
          } else if (ev.type === 'done' || ev.type === 'error') {
            patchAssistant((m) => ({
              ...m,
              content: ev.response || m.content,
              artifacts: ev.artifacts,
              error: ev.error,
            }));
          }
        }, controller.signal, saveMarkdown);
      } catch (e) {
        if (e instanceof Error && e.name === 'AbortError') {
          // 用户主动终止：保留已流式返回的内容，不报错、不回退到非流式
          return;
        }
        const msg = e instanceof Error ? e.message : String(e);
        if (!received && /^HTTP (404|405|501):/.test(msg)) {
          // 流式通道不可用，回退到非流式单轮
          try {
            const res = await sendChat(prompt, undefined, undefined, history, saveMarkdown);
            patchAssistant((m) => ({
              ...m,
              content: res.response || m.content || '(empty response)',
              toolCalls: res.toolCalls,
              artifacts: res.artifacts,
              error: res.error,
            }));
          } catch (e2) {
            const msg2 = e2 instanceof Error ? e2.message : String(e2);
            patchAssistant((m) => ({ ...m, error: msg2 }));
          }
        } else {
          patchAssistant((m) => ({ ...m, error: msg }));
        }
      } finally {
        delete abortRef.current[sid];
        const next = { ...pendingRef.current };
        delete next[sid];
        pendingRef.current = next;
        setPendingIds(next);
      }
    },
    [input, activeId, messages, saveMarkdown]
  );

  const stop = useCallback(() => {
    const controller = activeId ? abortRef.current[activeId] : undefined;
    if (controller) {
      controller.abort();
    }
  }, [activeId]);

  const copyMessage = useCallback(async (content: string, idx: number) => {
    const ok = await copyText(content);
    if (ok) {
      const key = String(idx);
      setCopiedKey(key);
      window.setTimeout(() => setCopiedKey((prev) => (prev === key ? null : prev)), 1500);
    }
  }, []);

  const sortedSessions = [...sessions].sort((a, b) => b.updatedAt - a.updatedAt);

  const styles = {
    container: { display: 'flex', height: '100vh' },
    sidebar: {
      width: 260,
      flexShrink: 0,
      borderRight: `1px solid ${theme.colors.border.medium}`,
      background: theme.colors.background.secondary,
      display: 'flex',
      flexDirection: 'column' as const,
      padding: 16,
      gap: 12,
    },
    sessionList: { flex: 1, overflowY: 'auto' as const, display: 'flex', flexDirection: 'column' as const, gap: 4 },
    sessionItem: (active: boolean) => ({
      padding: '10px 12px',
      borderRadius: 8,
      cursor: 'pointer',
      background: active ? theme.colors.primary.transparent : 'transparent',
      color: active ? theme.colors.primary.main : theme.colors.text.primary,
      display: 'flex',
      flexDirection: 'column' as const,
      gap: 4,
      transition: 'background 0.15s',
    }),
    sessionTitle: {
      fontSize: theme.typography.body.fontSize,
      fontWeight: 500,
      overflow: 'hidden',
      textOverflow: 'ellipsis',
      whiteSpace: 'nowrap' as const,
    },
    sessionMeta: {
      display: 'flex',
      justifyContent: 'space-between',
      alignItems: 'center',
      color: theme.colors.text.secondary,
      fontSize: theme.typography.bodySmall.fontSize,
    },
    empty: { color: theme.colors.text.secondary, fontSize: theme.typography.bodySmall.fontSize, padding: '8px 4px' },
    main: { flex: 1, display: 'flex', flexDirection: 'column' as const, minWidth: 0 },
    header: {
      padding: '16px 24px',
      borderBottom: `1px solid ${theme.colors.border.medium}`,
      display: 'flex',
      justifyContent: 'space-between',
      alignItems: 'center',
    },
    title: { fontSize: theme.typography.h3.fontSize, fontWeight: 600, margin: 0 },
    sub: { color: theme.colors.text.secondary, fontSize: theme.typography.bodySmall.fontSize },
    messages: { flex: 1, overflowY: 'auto' as const, padding: '24px' },
    bubble: (role: 'user' | 'assistant') => ({
      maxWidth: '80%',
      marginBottom: 16,
      padding: '12px 16px',
      borderRadius: 12,
      background: role === 'user' ? theme.colors.primary.main : theme.colors.background.secondary,
      color: role === 'user' ? theme.colors.primary.contrastText : theme.colors.text.primary,
      marginLeft: role === 'user' ? 'auto' : 0,
      whiteSpace: 'pre-wrap' as const,
      wordBreak: 'break-word' as const,
    }),
    copyRow: { display: 'flex', justifyContent: 'flex-end' as const, marginBottom: 4 },
    tools: { marginTop: 10, display: 'flex', flexDirection: 'column' as const, gap: 8 },
    toolCard: {
      background: theme.colors.background.canvas,
      border: `1px solid ${theme.colors.border.medium}`,
      borderRadius: 8,
      padding: '8px 10px',
      display: 'flex',
      flexDirection: 'column' as const,
      gap: 6,
      maxWidth: '100%',
    },
    toolHeader: { display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 8 },
    toolName: { fontWeight: 500, fontSize: theme.typography.bodySmall.fontSize, wordBreak: 'break-all' as const },
    toolDetail: {
      fontSize: theme.typography.bodySmall.fontSize,
      color: theme.colors.text.secondary,
      whiteSpace: 'pre-wrap' as const,
      wordBreak: 'break-word' as const,
      maxHeight: 120,
      overflowY: 'auto' as const,
    },
    toolResult: {
      margin: 0,
      fontSize: theme.typography.bodySmall.fontSize,
      color: theme.colors.text.secondary,
      whiteSpace: 'pre-wrap' as const,
      wordBreak: 'break-word' as const,
      maxHeight: 160,
      overflowY: 'auto' as const,
      background: theme.colors.background.secondary,
      padding: '6px 8px',
      borderRadius: 6,
    },
    toolError: {
      color: theme.colors.error.main,
      fontSize: theme.typography.bodySmall.fontSize,
      whiteSpace: 'pre-wrap' as const,
      wordBreak: 'break-word' as const,
    },
    toolMeta: { color: theme.colors.text.secondary, fontSize: theme.typography.bodySmall.fontSize },
    inputRow: { padding: '16px 24px', borderTop: `1px solid ${theme.colors.border.medium}`, display: 'flex', gap: 12 },
    footer: { padding: '8px 24px', color: theme.colors.text.secondary, fontSize: theme.typography.bodySmall.fontSize },
  };

  return (
    <div style={styles.container}>
      <style>{`
        .zcode-md { white-space: normal; word-break: break-word; }
        .zcode-md > *:first-child { margin-top: 0; }
        .zcode-md > *:last-child { margin-bottom: 0; }
        .zcode-md p { margin: 0.5em 0; }
        .zcode-md table { border-collapse: collapse; margin: 0.75em 0; width: auto; display: block; overflow-x: auto; }
        .zcode-md th, .zcode-md td { border: 1px solid ${theme.colors.border.medium}; padding: 6px 10px; text-align: left; }
        .zcode-md th { background: ${theme.colors.background.canvas}; font-weight: 600; }
        .zcode-md code { background: ${theme.colors.background.canvas}; padding: 1px 5px; border-radius: 4px; font-family: monospace; font-size: 0.92em; }
        .zcode-md pre { background: ${theme.colors.background.canvas}; padding: 10px 12px; border-radius: 6px; overflow-x: auto; }
        .zcode-md pre code { background: transparent; padding: 0; }
        .zcode-md a { color: ${theme.colors.primary.main}; }
        .zcode-md ul, .zcode-md ol { padding-left: 20px; margin: 0.5em 0; }
        .zcode-md blockquote { border-left: 3px solid ${theme.colors.border.medium}; margin: 0.75em 0; padding-left: 12px; color: ${theme.colors.text.secondary}; }
        .zcode-md h1, .zcode-md h2, .zcode-md h3, .zcode-md h4 { margin: 0.75em 0 0.4em; }
        .zcode-md img { max-width: 100%; }
        .zcode-md hr { border: none; border-top: 1px solid ${theme.colors.border.medium}; margin: 1em 0; }
      `}</style>
      <aside style={styles.sidebar}>
        <Button icon="plus" variant="secondary" size="sm" onClick={createSession}>
          新建对话
        </Button>
        <div style={styles.sessionList}>
          {sortedSessions.length === 0 ? (
            <div style={styles.empty}>暂无历史对话，点击上方按钮开始</div>
          ) : (
            sortedSessions.map((s) => (
              <div
                key={s.id}
                style={styles.sessionItem(s.id === activeId)}
                onClick={() => setActiveId(s.id)}
                role="button"
                tabIndex={0}
                onKeyDown={(e) => {
                  if (e.key === 'Enter' || e.key === ' ') {
                    e.preventDefault();
                    setActiveId(s.id);
                  }
                }}
              >
                <div style={styles.sessionTitle}>{s.title || '新对话'}</div>
                <div style={styles.sessionMeta}>
                  <span>{formatTime(s.updatedAt)}</span>
                  <Button
                    icon="trash-alt"
                    size="sm"
                    variant="destructive"
                    fill="text"
                    aria-label="删除对话"
                    onClick={(e) => {
                      e.stopPropagation();
                      deleteSession(s.id);
                    }}
                  />
                </div>
              </div>
            ))
          )}
        </div>
      </aside>

      <div style={styles.main}>
        <div style={styles.header}>
          <div>
            <h3 style={styles.title}>ZCode Grafana Assistant</h3>
            <span style={styles.sub}>
              {catalog
                ? `MCP 服务: ${catalog.servers.join(', ')} · 可用 Grafana 工具: ${catalog.grafanaTools.length} 个`
                : '由 ZCode agent + Grafana MCP 驱动'}
            </span>
          </div>
          {config && (
            <Badge text={config.model || config.provider.model || 'auto'} color="blue" icon="bolt" />
          )}
        </div>

        <div style={styles.messages} ref={scrollRef}>
          {messages.length === 0 && (
            <div style={{ color: theme.colors.text.secondary, marginBottom: 24 }}>
              <p>我可以帮你完成可观测性联动分析，例如：</p>
              <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
                {SUGGESTIONS.map((s) => (
                  <Button key={s} variant="secondary" fill="outline" onClick={() => send(s)} disabled={activePending}>
                    {s}
                  </Button>
                ))}
              </div>
            </div>
          )}
          {messages.map((m, i) => {
            // 空 assistant 气泡（尚无任何文字/工具/错误返回）不提前渲染，等有流式内容再显示
            if (m.role === 'assistant' && !m.content && !(m.toolCalls && m.toolCalls.length > 0) && !m.artifacts?.length && !m.error) {
              return null;
            }
            return (
            <div key={i} style={styles.bubble(m.role)}>
              {m.toolCalls && m.toolCalls.length > 0 && (
                <div style={styles.tools}>
                  {m.toolCalls.map((t, j) => {
                    const meta = TOOL_STATUS_META[t.status ?? ''] ?? { color: 'blue' as const, label: t.status ?? '执行中' };
                    return (
                      <div key={t.id ?? j} style={styles.toolCard}>
                        <div style={styles.toolHeader}>
                          <span style={styles.toolName}>{t.name}</span>
                          <Badge text={meta.label} color={meta.color} />
                        </div>
                        {t.input && (
                          <div style={styles.toolDetail} title={t.input}>
                            {t.input}
                          </div>
                        )}
                        {t.result && <pre style={styles.toolResult}>{t.result}</pre>}
                        {t.error && <div style={styles.toolError}>{t.error}</div>}
                        {t.status === 'progress' && t.elapsedMs != null && (
                          <div style={styles.toolMeta}>已运行 {t.elapsedMs}ms</div>
                        )}
                      </div>
                    );
                  })}
                </div>
              )}
              {m.role === 'assistant' ? (
                m.content ? (
                  <>
                    <div style={styles.copyRow}>
                      <Button
                        size="sm"
                        variant="secondary"
                        fill="text"
                        icon={copiedKey === String(i) ? 'check' : 'copy'}
                        onClick={() => void copyMessage(m.content, i)}
                      >
                        {copiedKey === String(i) ? '已复制' : '复制'}
                      </Button>
                    </div>
                    <div className="zcode-md">
                      <ReactMarkdown remarkPlugins={[remarkGfm]}>{m.content}</ReactMarkdown>
                    </div>
                  </>
                ) : null
              ) : (
                m.content
              )}
              {!!m.artifacts?.length && (
                <div style={{ marginTop: 12, borderTop: '1px solid ' + theme.colors.border.weak, paddingTop: 8 }}>
                  <strong>产物 · output</strong>
                  {m.artifacts.map((file) => (
                    <div key={file.id} style={{ marginTop: 6, overflowWrap: 'anywhere' }}>
                      {/* Keep Grafana's SPA router from handling the resource URL as a page. */}
                      <a
                        href={artifactUrl(file.id)}
                        download={file.name}
                        target="_blank"
                        rel="noopener noreferrer"
                        onClick={(event) => event.stopPropagation()}
                        style={{ color: theme.colors.text.link }}
                      >
                        下载 {file.name}
                      </a>
                      <span style={{ marginLeft: 8, color: theme.colors.text.secondary }}>
                        {file.size < 1024 ? file.size + ' B' : (file.size / 1024).toFixed(1) + ' KB'}
                      </span>
                    </div>
                  ))}
                </div>
              )}
              {m.error && (
                <div style={{ marginTop: 8 }}>
                  <Alert title="执行失败" severity="error">
                    {m.error}
                  </Alert>
                </div>
              )}
            </div>
            );
          })}
          {activePending && (
            <div style={{ display: 'flex', alignItems: 'center', gap: 8, color: theme.colors.text.secondary }}>
              <Spinner size={16} /> 正在分析并调用工具…
            </div>
          )}
        </div>

        <div style={styles.inputRow}>
          <TextArea
            value={input}
            onChange={(e) => setInput(e.currentTarget.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && !e.shiftKey) {
                e.preventDefault();
                send();
              }
            }}
            placeholder="输入问题，例如：帮我定位最近一次告警的根因，关联日志、链路和指标"
            rows={2}
            disabled={activePending}
          />
          {activePending ? (
            <Button icon="times" variant="destructive" onClick={stop}>
              停止
            </Button>
          ) : (
            <Button icon="arrow-right" onClick={() => send()} disabled={!input.trim()}>
              发送
            </Button>
          )}
        </div>

        <div style={styles.footer}>
          <label>
            <input type="checkbox" checked={saveMarkdown} onChange={(e) => setSaveMarkdown(e.currentTarget.checked)} />
            {' '}保存回答为 Markdown
          </label>
          {' · '}也可直接要求生成 CSV、JSON 等文件 · Enter 发送 · Shift+Enter 换行
        </div>
      </div>
    </div>
  );
};
