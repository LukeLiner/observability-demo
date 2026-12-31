import React, { useEffect, useState } from 'react';
import { AppPluginMeta, PluginConfigPageProps } from '@grafana/data';
import { getBackendSrv } from '@grafana/runtime';
import { getConfig } from '../api/backend';
import {
  Alert,
  Button,
  Field,
  FieldSet,
  IconButton,
  Input,
  Select,
  Switch,
  Tab,
  TabContent,
  TabsBar,
  TextArea,
  useTheme2,
} from '@grafana/ui';

const MODES = [
  { label: 'Yolo', value: 'yolo' },
  { label: 'Plan', value: 'plan' },
  { label: 'Build', value: 'build' },
  { label: 'Edit', value: 'edit' },
];

const PROVIDERS = [
  { label: 'GLM (智谱)', value: 'glm' },
  { label: 'OpenAI', value: 'openai' },
  { label: '自定义', value: 'custom' },
];

const MCP_TYPES = [
  { label: 'stdio（本地进程）', value: 'stdio' },
  { label: 'HTTP（远程）', value: 'http' },
  { label: 'SSE（远程）', value: 'sse' },
];

type TabKey = 'model' | 'mcp' | 'skill';

interface MCPServerDraft {
  name: string;
  type: 'stdio' | 'http' | 'sse';
  command: string;
  argsText: string;
  envText: string;
  url: string;
  headersText: string;
}

interface SkillDraft {
  name: string;
  description: string;
  instructions: string;
}

function emptyMCPServer(): MCPServerDraft {
  return { name: '', type: 'stdio', command: '', argsText: '', envText: '', url: '', headersText: '' };
}

function parseKeyValueLines(text: string): Array<{ name: string; value: string }> {
  return text
    .split('\n')
    .map((l) => l.trim())
    .filter(Boolean)
    .map((l) => {
      const i = l.indexOf('=');
      return i === -1 ? { name: l, value: '' } : { name: l.slice(0, i).trim(), value: l.slice(i + 1).trim() };
    });
}

function serializeMCPServers(drafts: MCPServerDraft[]) {
  return drafts
    .filter((d) => d.name.trim())
    .map((d) => {
      const server: Record<string, unknown> = { name: d.name.trim(), type: d.type };
      if (d.type === 'stdio') {
        server.command = d.command.trim();
        server.args = d.argsText.split(/\s+/).filter(Boolean);
        if (d.envText.trim()) {
          server.env = parseKeyValueLines(d.envText);
        }
      } else {
        server.url = d.url.trim();
        if (d.headersText.trim()) {
          server.headers = parseKeyValueLines(d.headersText);
        }
      }
      return server;
    });
}

function deserializeMCPServers(servers: Array<Record<string, any>> | undefined): MCPServerDraft[] {
  return (servers ?? []).map((s) => ({
    name: s.name ?? '',
    type: s.type === 'http' || s.type === 'sse' ? s.type : 'stdio',
    command: s.command ?? '',
    argsText: (s.args ?? []).join(' '),
    envText: (s.env ?? []).map((e: { name: string; value: string }) => `${e.name}=${e.value}`).join('\n'),
    url: s.url ?? '',
    headersText: (s.headers ?? [])
      .map((h: { name: string; value: string }) => `${h.name}: ${h.value}`)
      .join('\n'),
  }));
}

export const AppConfig: React.FC<PluginConfigPageProps<AppPluginMeta>> = ({ plugin }) => {
  const theme = useTheme2();
  const meta = plugin.meta;
  const jsonData = (meta.jsonData ?? {}) as Record<string, any>;
  const secureJsonFields = (meta.secureJsonFields ?? {}) as Record<string, boolean>;

  const [tab, setTab] = useState<TabKey>('model');
  const [zcodeCliPath, setZcodeCliPath] = useState(jsonData.zcodeCliPath ?? 'zcode');
  const [workspacePath, setWorkspacePath] = useState(jsonData.workspacePath ?? '');
  const [agentTimeoutSeconds, setTimeoutSeconds] = useState(jsonData.agentTimeoutSeconds ?? 1800);
  const [agentIdleTimeoutSeconds, setIdleSeconds] = useState(jsonData.agentIdleTimeoutSeconds ?? 180);
  const [runtimeOptions, setRuntimeOptions] = useState<Record<string, unknown>>({});
  const [mode, setMode] = useState(jsonData.mode ?? 'yolo');
  const [provider, setProvider] = useState(jsonData.provider?.provider ?? 'glm');
  const [baseUrl, setBaseUrl] = useState(jsonData.provider?.baseUrl ?? '');
  const [model, setModel] = useState(jsonData.model ?? jsonData.provider?.model ?? '');
  const [apiKey, setApiKey] = useState('');
  const [grafanaToken, setGrafanaToken] = useState('');
  const [grafanaMcpEnabled, setGrafanaMcpEnabled] = useState<boolean>(true);
  const [gcxEnabled, setGcxEnabled] = useState<boolean>(false);
  const [mcpServers, setMcpServers] = useState<MCPServerDraft[]>(() => {
    const drafts = deserializeMCPServers(jsonData.mcpServers);
    return drafts.length ? drafts : [emptyMCPServer()];
  });
  const [skills, setSkills] = useState<SkillDraft[]>(() =>
    (jsonData.skills ?? []).map((s: any) => ({
      name: s.name ?? '',
      description: s.description ?? '',
      instructions: s.instructions ?? '',
    }))
  );
  const [saving, setSaving] = useState(false);
  const [saved, setSaved] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const hasApiKey = !!secureJsonFields.providerApiKey;
  const hasGrafanaToken = !!secureJsonFields.grafanaServiceAccountToken;

  useEffect(() => {
    setSaved(false);
  }, [zcodeCliPath, workspacePath, agentTimeoutSeconds, agentIdleTimeoutSeconds, mode, provider, baseUrl, model, apiKey, grafanaToken, grafanaMcpEnabled, gcxEnabled, mcpServers, skills]);

  // Grafana 前端配置页的 plugin.meta.jsonData 通常是空的（provisioning 注入的
  // jsonData 不会出现在前端 boot 数据的 settings.apps 里），因此用后端 /api/config
  // 拉取「当前生效配置」来初始化表单，避免 MCP / Skill 显示为空。
  useEffect(() => {
    let cancelled = false;
    getConfig()
      .then((cfg) => {
        if (cancelled) {
          return;
        }
        setZcodeCliPath(cfg.zcodeCliPath || 'zcode');
        setWorkspacePath(cfg.workspacePath || '');
        setTimeoutSeconds(cfg.agentTimeoutSeconds || 1800);
        setIdleSeconds(cfg.agentIdleTimeoutSeconds || 180);
        const { gcxPath, gcxOrgId, gcxAllowlist, zcodeArgs } = cfg;
        setRuntimeOptions({ gcxPath, gcxOrgId, gcxAllowlist, zcodeArgs });
        setMode(cfg.mode || 'yolo');
        setProvider(cfg.provider?.provider || 'glm');
        setBaseUrl(cfg.provider?.baseUrl || '');
        setModel(cfg.model || cfg.provider?.model || '');
        setGrafanaMcpEnabled(cfg.grafanaMcpEnabled ?? true);
        setGcxEnabled(cfg.gcxEnabled ?? false);
        const drafts = deserializeMCPServers(cfg.mcpServers);
        setMcpServers(drafts.length ? drafts : [emptyMCPServer()]);
        setSkills(
          (cfg.skills ?? []).map((s) => ({
            name: s.name ?? '',
            description: s.description ?? '',
            instructions: s.instructions ?? '',
          }))
        );
      })
      .catch(() => {
        // 拉取失败时保留 plugin.meta.jsonData 的初始值
      });
    return () => {
      cancelled = true;
    };
  }, []);

  const updateMCPServer = (idx: number, patch: Partial<MCPServerDraft>) =>
    setMcpServers((prev) => prev.map((s, i) => (i === idx ? { ...s, ...patch } : s)));
  const removeMCPServer = (idx: number) => setMcpServers((prev) => prev.filter((_, i) => i !== idx));
  const updateSkill = (idx: number, patch: Partial<SkillDraft>) =>
    setSkills((prev) => prev.map((s, i) => (i === idx ? { ...s, ...patch } : s)));
  const removeSkill = (idx: number) => setSkills((prev) => prev.filter((_, i) => i !== idx));

  const onSave = async () => {
    if (![agentTimeoutSeconds, agentIdleTimeoutSeconds].every((value) => Number.isInteger(value) && value > 0)) {
      setError('超时秒数必须是正整数');
      return;
    }
    setSaving(true);
    setError(null);
    const jsonDataPayload = {
      zcodeCliPath,
      workspacePath,
      ...runtimeOptions,
      agentTimeoutSeconds,
      agentIdleTimeoutSeconds,
      mode,
      model,
      provider: { provider, baseUrl, model },
      grafanaMcpEnabled,
      gcxEnabled,
      mcpServers: serializeMCPServers(mcpServers),
      skills: skills
        .filter((s) => s.name.trim() && s.instructions.trim())
        .map((s) => ({ name: s.name.trim(), description: s.description.trim(), instructions: s.instructions })),
    };
    const secureJsonData: Record<string, string> = {};
    const secureJsonFieldsPayload: Record<string, boolean> = {};
    if (apiKey) {
      secureJsonData.providerApiKey = apiKey;
      secureJsonFieldsPayload.providerApiKey = true;
    } else if (hasApiKey) {
      secureJsonFieldsPayload.providerApiKey = false;
    }
    if (grafanaToken) {
      secureJsonData.grafanaServiceAccountToken = grafanaToken;
      secureJsonFieldsPayload.grafanaServiceAccountToken = true;
    } else if (hasGrafanaToken) {
      secureJsonFieldsPayload.grafanaServiceAccountToken = false;
    }
    try {
      await getBackendSrv().post(`api/plugins/${meta.id}/settings`, {
        enabled: true,
        pinned: true,
        jsonData: jsonDataPayload,
        secureJsonData,
        secureJsonFields: secureJsonFieldsPayload,
      });
      setApiKey('');
      setGrafanaToken('');
      setSaved(true);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setSaving(false);
    }
  };

  const cardStyle: React.CSSProperties = {
    border: `1px solid ${theme.colors.border.medium}`,
    borderRadius: theme.shape.radius.default,
    padding: theme.spacing(2),
    marginBottom: theme.spacing(2),
  };

  return (
    <div style={{ padding: 24, maxWidth: 900 }}>
      <h3 style={{ marginBottom: 4 }}>ZCode Grafana Assistant 配置</h3>
      <p style={{ color: theme.colors.text.secondary, marginBottom: 16 }}>
        配置 ZCode agent 运行时、模型接入、MCP 服务与 Skill 技能。
      </p>

      <TabsBar>
        <Tab label="模型接入" active={tab === 'model'} onChangeTab={() => setTab('model')} />
        <Tab label="MCP 配置" active={tab === 'mcp'} onChangeTab={() => setTab('mcp')} />
        <Tab label="Skill 配置" active={tab === 'skill'} onChangeTab={() => setTab('skill')} />
      </TabsBar>

      <TabContent>
        {tab === 'model' && (
          <>
            <FieldSet label="运行时">
              <Field label="ZCode CLI 路径" description="zcode 可执行文件路径（默认在 PATH 上）">
                <Input value={zcodeCliPath} onChange={(e) => setZcodeCliPath(e.currentTarget.value)} />
              </Field>
              <Field label="Agent 工作目录" description="文件保存在工作区的 output 子目录。留空使用临时目录，持久化请挂载可写卷。">
                <Input value={workspacePath} onChange={(e) => setWorkspacePath(e.currentTarget.value)} placeholder="/tmp/zcode-workspace" />
              </Field>
              <Field label="整轮时限（秒）" description="包括模型生成、工具调用和重试在内的总时长上限">
                <Input type="number" min={1} value={agentTimeoutSeconds} onChange={(e) => setTimeoutSeconds(Number(e.currentTarget.value))} />
              </Field>
              <Field label="无进展时限（秒）" description="模型或工具有新进展时重新计时，连接心跳不计入进展">
                <Input type="number" min={1} value={agentIdleTimeoutSeconds} onChange={(e) => setIdleSeconds(Number(e.currentTarget.value))} />
              </Field>
              <Field label="协作模式">
                <Select options={MODES} value={mode} onChange={(v) => setMode(v.value ?? 'yolo')} width="auto" />
              </Field>
            </FieldSet>

            <FieldSet label="大模型接入（OpenAI 兼容）">
              <Field label="Provider" description="模型服务商标签，仅作标识">
                <Select options={PROVIDERS} value={provider} onChange={(v) => setProvider(v.value ?? 'custom')} width="auto" />
              </Field>
              <Field label="Base URL" description="OpenAI 兼容接口地址（GLM / OpenAI / 本地 vLLM / Ollama）">
                <Input value={baseUrl} onChange={(e) => setBaseUrl(e.currentTarget.value)} placeholder="https://open.bigmodel.cn/api/paas/v4" />
              </Field>
              <Field label="模型" description="默认模型 id，例如 glm-4-plus / gpt-4o">
                <Input value={model} onChange={(e) => setModel(e.currentTarget.value)} placeholder="glm-4-plus" />
              </Field>
              <Field label="API Key" description={hasApiKey ? '已配置。输入新值可覆盖，留空保持不变。' : '模型服务的鉴权密钥（存入 secureJsonData）'}>
                <Input type="password" value={apiKey} onChange={(e) => setApiKey(e.currentTarget.value)} />
              </Field>
            </FieldSet>
          </>
        )}

        {tab === 'mcp' && (
          <>
            <FieldSet label="MCP 服务开关">
              <Field
                label="Grafana MCP（官方 mcp-grafana sidecar）"
                description="关闭后 agent 会话不再注册 grafana MCP 服务；重新开启会自动补回默认 SSE 条目"
              >
                <Switch
                  value={grafanaMcpEnabled}
                  onChange={(e) => setGrafanaMcpEnabled(e.currentTarget.checked)}
                />
              </Field>
              <Field
                label="gcx（Grafana 官方 CLI，只读）"
                description="开启后注册只读的 gcx stdio MCP 服务（gcx_api / gcx_run / gcx_help）"
              >
                <Switch value={gcxEnabled} onChange={(e) => setGcxEnabled(e.currentTarget.checked)} />
              </Field>
            </FieldSet>

            <FieldSet label="Grafana 凭据">
              <Field label="Grafana Service Account Token" description={hasGrafanaToken ? '已配置。输入新值可覆盖，留空保持不变。' : '若配置了名为 grafana 的 MCP server，此 token 自动注入为 GRAFANA_SERVICE_ACCOUNT_TOKEN'}>
                <Input type="password" value={grafanaToken} onChange={(e) => setGrafanaToken(e.currentTarget.value)} placeholder="glsa_..." />
              </Field>
            </FieldSet>

            <FieldSet label="MCP Servers">
              {mcpServers.map((s, i) => (
                <div key={i} style={cardStyle}>
                  <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: 8 }}>
                    <strong>Server #{i + 1}</strong>
                    <IconButton name="trash-alt" aria-label="删除" tooltip="删除此 server" onClick={() => removeMCPServer(i)} />
                  </div>
                  <Field label="名称">
                    <Input value={s.name} onChange={(e) => updateMCPServer(i, { name: e.currentTarget.value })} placeholder="grafana" />
                  </Field>
                  <Field label="类型">
                    <Select
                      options={MCP_TYPES}
                      value={s.type}
                      onChange={(v) => updateMCPServer(i, { type: (v.value as MCPServerDraft['type']) ?? 'stdio' })}
                      width="auto"
                    />
                  </Field>
                  {s.type === 'stdio' ? (
                    <>
                      <Field label="命令">
                        <Input value={s.command} onChange={(e) => updateMCPServer(i, { command: e.currentTarget.value })} placeholder="uvx" />
                      </Field>
                      <Field label="参数" description="以空格分隔">
                        <Input value={s.argsText} onChange={(e) => updateMCPServer(i, { argsText: e.currentTarget.value })} placeholder="mcp-grafana" />
                      </Field>
                      <Field label="环境变量" description="每行一个 NAME=value">
                        <TextArea rows={3} value={s.envText} onChange={(e) => updateMCPServer(i, { envText: e.currentTarget.value })} placeholder="GRAFANA_URL=http://localhost:3000" />
                      </Field>
                    </>
                  ) : (
                    <>
                      <Field label="URL">
                        <Input value={s.url} onChange={(e) => updateMCPServer(i, { url: e.currentTarget.value })} placeholder="https://example.com/mcp" />
                      </Field>
                      <Field label="请求头" description="每行一个 Name: value">
                        <TextArea rows={3} value={s.headersText} onChange={(e) => updateMCPServer(i, { headersText: e.currentTarget.value })} placeholder="Authorization: Bearer ..." />
                      </Field>
                    </>
                  )}
                </div>
              ))}
              <Button variant="secondary" icon="plus" onClick={() => setMcpServers((prev) => [...prev, emptyMCPServer()])}>
                添加 MCP Server
              </Button>
            </FieldSet>
          </>
        )}

        {tab === 'skill' && (
          <FieldSet label="Skills">
            {skills.length === 0 && (
              <p style={{ color: theme.colors.text.secondary }}>
                尚未配置 Skill。Skill 会被写入 agent 的 HOME 目录（$HOME/.zcode/skills/&lt;name&gt;/SKILL.md），供 ZCode agent 运行时按需调用。
              </p>
            )}
            {skills.map((s, i) => (
              <div key={i} style={cardStyle}>
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: 8 }}>
                  <strong>Skill #{i + 1}</strong>
                  <IconButton name="trash-alt" aria-label="删除" tooltip="删除此 skill" onClick={() => removeSkill(i)} />
                </div>
                <Field label="名称" description="唯一标识，仅限字母/数字/._-">
                  <Input value={s.name} onChange={(e) => updateSkill(i, { name: e.currentTarget.value })} placeholder="grafana-dashboard-builder" />
                </Field>
                <Field label="描述" description="一句话说明该 skill 的用途，供 agent 决定何时调用">
                  <Input value={s.description} onChange={(e) => updateSkill(i, { description: e.currentTarget.value })} placeholder="创建 Grafana 仪表盘的规范与步骤" />
                </Field>
                <Field label="指令内容" description="SKILL.md 正文，即给 agent 的完整指引">
                  <TextArea rows={8} value={s.instructions} onChange={(e) => updateSkill(i, { instructions: e.currentTarget.value })} placeholder="你是仪表盘构建专家…" />
                </Field>
              </div>
            ))}
            <Button variant="secondary" icon="plus" onClick={() => setSkills((prev) => [...prev, { name: '', description: '', instructions: '' }])}>
              添加 Skill
            </Button>
          </FieldSet>
        )}
      </TabContent>

      {error && <Alert title="保存失败" severity="error">{error}</Alert>}
      {saved && <Alert title="已保存" severity="success" />}

      <Button variant="primary" onClick={onSave} disabled={saving}>
        {saving ? '保存中…' : '保存配置'}
      </Button>
    </div>
  );
};
