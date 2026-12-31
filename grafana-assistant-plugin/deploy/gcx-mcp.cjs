#!/usr/bin/env node
'use strict';

// ============================================================================
// gcx-mcp —— 把 Grafana 官方 CLI `gcx` 暴露为只读 MCP 工具（stdio / JSON-RPC 2.0）
//
// 背景：gcx 没有 `mcp` 子命令，agent 无法把它直接当 MCP 服务使用；插件又是
//       `yolo` 模式（所有工具自动放行，没有确认环节），所以这里在包装层强制只读：
//         1. gcx_api   只发 GET，路径必须是 /api/ 或 /apis/ 开头的站内相对路径
//         2. gcx_run   子命令必须在允许列表内，且动词必须是只读动词
//                      （get / list / search / query / status ...），写入类参数一律拒绝
//         3. gcx_help  只读取 gcx 自带的帮助文本，不访问集群
//       第二道防线是凭据本身：Grafana 里给 gcx 用的是 Viewer 角色的 Service Account。
//
// 运行环境：zcode-runtime 内的 musl node（通过 gcx-mcp wrapper 启动）。只用 Node 内置模块。
// 连接信息来自环境变量（由插件后端 buildCLIEnv 注入，zcode 再传给本进程）：
//   GRAFANA_SERVER   Grafana 地址
//   GRAFANA_ORG_ID   组织 ID
//   GRAFANA_TOKEN    只读 Service Account 令牌
// 可选：
//   GCX_PATH             gcx 二进制路径（默认与本脚本同目录的 ./gcx）
//   GCX_ALLOWLIST        JSON 数组，覆盖默认的子命令允许列表
//   GCX_TIMEOUT_MS       单条命令超时（默认 60000）
//   GCX_MAX_OUTPUT_CHARS 返回给模型的输出上限（默认 20000）
// ============================================================================

const { spawnSync } = require('child_process');
const fs = require('fs');
const path = require('path');

const SERVER_NAME = 'gcx-mcp';
const SERVER_VERSION = '1.0.0';
const PROTOCOL_VERSION = '2024-11-05';

const GCX_PATH = process.env.GCX_PATH || path.join(__dirname, 'gcx');
const TIMEOUT_MS = Number(process.env.GCX_TIMEOUT_MS) || 60000;
const MAX_OUTPUT_CHARS = Number(process.env.GCX_MAX_OUTPUT_CHARS) || 20000;

// 默认允许的 gcx 子命令（可用 GCX_ALLOWLIST 覆盖）。不在列表内的一律拒绝，
// 包括会写文件或改配置的 config / dev / agent / ext / login 等。
const DEFAULT_SUBCOMMANDS = [
  'api', 'dashboards', 'datasources', 'alert', 'resources', 'org', 'annotations',
  'metrics', 'logs', 'traces', 'profiles', 'kg', 'docs', 'commands', 'version',
];

// 只读动词：gcx_run 的最后一个非参数单词必须是其中之一。
const READ_ONLY_VERBS = new Set([
  'get', 'list', 'search', 'query', 'status', 'export', 'history', 'versions',
  'check', 'view', 'path', 'list-contexts', 'help-tree', 'list-alerts',
]);

// config 子命令只放行不落盘的几个动词。
const CONFIG_READ_ONLY_VERBS = new Set(['check', 'view', 'path', 'list-contexts']);

// 单词黑名单：即使子命令、动词都合规，出现这些也拒绝。
const DENIED_WORDS = new Set([
  'login', 'signup', 'setup', 'ext', 'completion', 'agent', 'dev', 'assistant',
  'create', 'delete', 'update', 'apply', 'push', 'pull', 'import', 'export-resources',
  'set', 'unset', 'install', 'uninstall', 'prune', 'upsert', 'promote', 'migrate',
  'run', 'exec', 'star', 'unstar', 'restore', 'rollback', 'pause', 'resume', 'send',
]);

// gcx_run 允许出现的选项（只读筛选/输出类，支持 --flag=value）。其余选项一律拒绝。
const ALLOWED_FLAG_RE = new RegExp(
  '^(-o|--output|--jq|--json|--limit|--query|--uid|--datasource|--dashboard-uid|--name|--type|' +
    '--expr|--time|--folder|--label|--tag|--since|--from|--to|--start|--end|--step|--span|--slice|--service|' +
    '--status|--state|--kind|--format|--no-color)(=.*)?$',
  'i'
);

const TOOLS = [
  {
    name: 'gcx_api',
    description:
      '通过 Grafana CLI (gcx) 对已配置的 Grafana 发起只读 GET 请求，访问任意 Grafana HTTP API。' +
      'path 必须是站内相对路径（以 /api/ 或 /apis/ 开头），例如 /api/health、/api/dashboards/uid/xxx、' +
      '/api/datasources、/apis/dashboard.grafana.app/v0alpha1/namespaces/default/dashboards。' +
      '只能读取，不能创建、修改或删除。可用 jq 过滤返回的 JSON 以减小输出。',
    inputSchema: {
      type: 'object',
      properties: {
        path: { type: 'string', description: '站内相对路径，以 /api/ 或 /apis/ 开头' },
        jq: { type: 'string', description: '可选，对返回 JSON 应用的 jq 表达式，例如 ".[] | {uid, title}"' },
      },
      required: ['path'],
    },
  },
  {
    name: 'gcx_run',
    description:
      '执行一条只读的 gcx 命令（Grafana CLI）。args 是去掉 gcx 本身之后的参数数组，' +
      '例如 ["dashboards","list"]（默认仅返回 uid、title、folder，完整内容请用 --jq 明确选取）或 ["metrics","query","--datasource","prometheus","up"]。' +
      '只允许只读子命令和只读动词（get / list / search / query / status 等），' +
      '写入、登录、安装、改配置的命令会被拒绝。输出固定为 JSON。' +
      '不确定命令写法时先用 gcx_help 查询。',
    inputSchema: {
      type: 'object',
      properties: {
        args: { type: 'array', items: { type: 'string' }, description: 'gcx 子命令及参数' },
      },
      required: ['args'],
    },
  },
  {
    name: 'gcx_help',
    description:
      '查看 gcx 自带的帮助信息（不访问集群）。command 留空时返回精简的命令树；' +
      '填写子命令（如 "metrics query"）时返回该命令的详细参数说明。',
    inputSchema: {
      type: 'object',
      properties: {
        command: { type: 'string', description: '可选，子命令，例如 "dashboards list"' },
      },
    },
  },
];

// ---- 只读校验 ------------------------------------------------------------

class DeniedError extends Error {}

function loadSubcommandAllowlist() {
  const raw = process.env.GCX_ALLOWLIST;
  if (!raw) return new Set(DEFAULT_SUBCOMMANDS);
  try {
    const arr = JSON.parse(raw);
    if (Array.isArray(arr)) return new Set(arr.map(String));
  } catch (_e) {
    // 配置非法时退回默认列表
  }
  return new Set(DEFAULT_SUBCOMMANDS);
}

const SUBCOMMANDS = loadSubcommandAllowlist();

function isFlag(arg) {
  return typeof arg === 'string' && arg.startsWith('-');
}

// 校验 gcx_run 的参数，返回规范化后的参数数组（统一追加 --agent、-o json）
function validateRunArgs(args) {
  if (!Array.isArray(args) || args.length === 0) {
    throw new DeniedError('args 必须是非空字符串数组');
  }
  const words = args.map((a) => String(a));
  for (const w of words) {
    if (/[\r\n\0]/.test(w)) throw new DeniedError(`参数包含非法字符：${JSON.stringify(w)}`);
  }

  const sub = words[0];
  if (sub === 'config') {
    // config 只放行不落盘的查看类动词
    const rest = words.slice(1);
    const verb = rest.find((w) => !isFlag(w)) || '';
    if (!CONFIG_READ_ONLY_VERBS.has(verb)) {
      throw new DeniedError(`config 只允许只读动词（${[...CONFIG_READ_ONLY_VERBS].join(' / ')}），收到：${verb || '(空)'}`);
    }
  } else {
    if (!SUBCOMMANDS.has(sub)) {
      throw new DeniedError(`子命令 "${sub}" 不在允许列表内，允许：${[...SUBCOMMANDS].join(', ')}`);
    }
    // 第一个参数之前的单词都是“路径”，最后一个必须是只读动词
    const pathWords = [];
    for (const w of words) {
      if (isFlag(w)) break;
      pathWords.push(w);
    }
    // A positional UID or query expression after the verb is not a verb.
    const positional = pathWords.length === 3 && (
      (['dashboards', 'datasources'].includes(sub) && words[1] === 'get') ||
      (['metrics', 'logs', 'traces'].includes(sub) && words[1] === 'query')
    );
    const verb = positional ? words[1] : pathWords[pathWords.length - 1];
    if (sub !== 'version' && sub !== 'commands' && sub !== 'help-tree' && !READ_ONLY_VERBS.has(verb)) {
      throw new DeniedError(`动词 "${verb || '(空)'}" 不是只读动词，允许：${[...READ_ONLY_VERBS].join(', ')}`);
    }
    for (const w of pathWords.slice(1)) {
      if (DENIED_WORDS.has(w)) throw new DeniedError(`不允许的命令：${w}`);
    }
  }

  // 参数只放行读类选项（含 --flag=value 写法）；-d / --data / -X / --method / -f / --config 等
  // 其余一律视为写入或改配置而拒绝。@file 形式的请求体也拒绝。
  for (const w of words) {
    if (isFlag(w)) {
      if (!ALLOWED_FLAG_RE.test(w)) throw new DeniedError(`不允许的参数：${w}`);
    } else if (w.startsWith('@')) {
      throw new DeniedError(`不允许读取文件作为请求体：${w}`);
    }
    if (DENIED_WORDS.has(w)) {
      throw new DeniedError(`不允许的命令词：${w}`);
    }
  }

  // A raw list contains every panel and routinely exceeds the tool budget.
  if (words.length === 2 && sub === 'dashboards' && words[1] === 'list') {
    words.push('--jq', '{items: [.items[] | {uid: .metadata.name, title: .spec.title, folder: .metadata.annotations["grafana.app/folder"]}], next: .metadata.continue}');
  }
  return [...words, '--agent'];
}

function validateApiPath(p) {
  const thePath = String(p == null ? '' : p).trim();
  if (!thePath.startsWith('/api/') && !thePath.startsWith('/apis/')) {
    throw new DeniedError('path 必须以 /api/ 或 /apis/ 开头');
  }
  if (/[\s\0]/.test(thePath)) throw new DeniedError('path 不能包含空白字符');
  return thePath;
}

function validateHelpCommand(command) {
  const cmd = String(command == null ? '' : command).trim();
  if (!cmd) return null;
  if (!/^[a-z0-9][a-z0-9 -]*$/.test(cmd)) {
    throw new DeniedError('command 只能包含小写字母、数字、空格和连字符');
  }
  return cmd.split(/\s+/);
}

// ---- 执行 ----------------------------------------------------------------

// 在输出里截断，并标注截断
function clamp(text) {
  const s = String(text == null ? '' : text);
  if (s.length <= MAX_OUTPUT_CHARS) return s;
  return s.slice(0, MAX_OUTPUT_CHARS) + `\n…(输出已截断，共 ${s.length} 字符；可用 --jq / --json 只取需要的字段)`;
}

// agent 模式下 gcx 会把过大的结果“溢写”到临时文件并只在 stdout 留一个引用
function expandSpill(stdout) {
  const s = String(stdout == null ? '' : stdout).trim();
  if (!s.startsWith('{') || s.indexOf('"gcx.spill_reference"') < 0) return stdout;
  try {
    const ref = JSON.parse(s);
    if (ref && ref.type === 'gcx.spill_reference' && typeof ref.spilled_to === 'string') {
      const data = fs.readFileSync(ref.spilled_to, 'utf8');
      try { fs.unlinkSync(ref.spilled_to); } catch (_e) { /* 临时文件清理失败可忽略 */ }
      return data;
    }
  } catch (_e) {
    return stdout;
  }
  return stdout;
}

function runGcx(args) {
  const res = spawnSync(GCX_PATH, args, {
    encoding: 'utf8',
    timeout: TIMEOUT_MS,
    killSignal: 'SIGKILL',
    maxBuffer: 64 * 1024 * 1024,
    env: process.env,
    stdio: ['ignore', 'pipe', 'pipe'],
    shell: false,
  });
  if (res.error) {
    if (res.error.code === 'ETIMEDOUT') throw new Error("命令超过 " + TIMEOUT_MS + "ms 未返回，已终止，请缩小查询范围");
    if (res.error.code === 'ENOENT') throw new Error(`找不到 gcx 二进制：${GCX_PATH}`);
    throw res.error;
  }
  const stdout = expandSpill(res.stdout);
  if (res.signal === 'SIGTERM') {
    return { exitCode: null, stdout: '', stderr: `命令超过 ${TIMEOUT_MS}ms 未返回，已终止` };
  }
  return { exitCode: res.status, stdout: clamp(stdout), stderr: clamp(res.stderr) };
}

function textResult(obj) {
  return {
    content: [{ type: 'text', text: JSON.stringify(obj) }],
    isError: false,
  };
}

function errorResult(text) {
  return { content: [{ type: 'text', text }], isError: true };
}

function deniedResult(e) {
  return errorResult(`已拒绝（只读模式）：${e.message}`);
}

async function callApi(args) {
  let thePath;
  try {
    thePath = validateApiPath(args.path);
  } catch (e) {
    return deniedResult(e);
  }
  const cmdArgs = ['api', thePath, '-X', 'GET', '-o', 'json', '--agent'];
  if (args.jq) {
    cmdArgs.push('--jq', String(args.jq));
  }
  const r = runGcx(cmdArgs);
  const out = textResult({
    command: `gcx ${cmdArgs.filter((a) => !/\s/.test(a)).join(' ')}`,
    exitCode: r.exitCode,
    stdout: r.stdout,
    stderr: r.stderr,
  });
  if (r.exitCode !== 0) out.isError = true;
  return out;
}

async function callRun(args) {
  let cmdArgs;
  try {
    cmdArgs = validateRunArgs(args.args);
  } catch (e) {
    return deniedResult(e);
  }
  const r = runGcx(cmdArgs);
  const out = textResult({
    command: `gcx ${cmdArgs.join(' ')}`,
    exitCode: r.exitCode,
    stdout: r.stdout,
    stderr: r.stderr,
  });
  if (r.exitCode !== 0) out.isError = true;
  return out;
}

async function callHelp(args) {
  let words;
  try {
    words = validateHelpCommand(args.command);
  } catch (e) {
    return deniedResult(e);
  }
  const cmdArgs = words ? [...words, '--help'] : ['help-tree'];
  const r = runGcx(cmdArgs);
  return textResult({
    command: `gcx ${cmdArgs.join(' ')}`,
    exitCode: r.exitCode,
    stdout: r.stdout,
    stderr: r.stderr,
  });
}

// ---- MCP stdio 传输 ------------------------------------------------------
// zcode 0.16+（官方 @modelcontextprotocol/client）的 stdio 传输是「换行分隔 JSON」；
// 部分客户端（LSP 风格）用 Content-Length 分帧。按首条入站字节自动识别，
// 出站跟随同一模式。

let framed = null; // null=未识别；true=Content-Length 分帧；false=换行分隔

function send(obj) {
  const body = Buffer.from(JSON.stringify(obj), 'utf8');
  if (framed === true) {
    process.stdout.write(`Content-Length: ${body.length}\r\n\r\n`);
    process.stdout.write(body);
  } else {
    process.stdout.write(body);
    process.stdout.write('\n');
  }
}

function readFrame(buf) {
  if (framed === null) {
    if (buf.length === 0) return null;
    framed = buf.slice(0, 15).toString('utf8').toLowerCase().startsWith('content-length:');
  }
  if (framed === true) {
    const headerEnd = buf.indexOf('\r\n\r\n');
    if (headerEnd < 0) return null;
    const header = buf.slice(0, headerEnd).toString('utf8');
    let contentLength = 0;
    for (const line of header.split('\r\n')) {
      const m = line.match(/^content-length\s*:\s*(\d+)\s*$/i);
      if (m) contentLength = parseInt(m[1], 10);
    }
    const bodyStart = headerEnd + 4;
    if (buf.length < bodyStart + contentLength) return null;
    return { consumed: bodyStart + contentLength, body: buf.slice(bodyStart, bodyStart + contentLength) };
  }
  const idx = buf.indexOf('\n');
  if (idx < 0) return null;
  const line = buf.slice(0, idx).toString('utf8').replace(/\r$/, '');
  return { consumed: idx + 1, body: Buffer.from(line, 'utf8') };
}

async function handle(msg) {
  const { method, params } = msg;
  if (method === 'initialize') {
    return {
      protocolVersion: (params && params.protocolVersion) || PROTOCOL_VERSION,
      capabilities: { tools: {} },
      serverInfo: { name: SERVER_NAME, version: SERVER_VERSION },
    };
  }
  if (method === 'ping') return {};
  if (method === 'tools/list') return { tools: TOOLS };
  if (method === 'tools/call') {
    const name = params && params.name;
    const args = (params && params.arguments) || {};
    try {
      if (name === 'gcx_api') return await callApi(args);
      if (name === 'gcx_run') return await callRun(args);
      if (name === 'gcx_help') return await callHelp(args);
      return errorResult(`未知工具：${name}`);
    } catch (e) {
      return errorResult(`gcx 执行失败：${(e && e.message) || e}`);
    }
  }
  // 通知类方法（notifications/initialized 等）无需响应
  return null;
}

function main() {
  let buf = Buffer.alloc(0);
  process.stdin.on('data', (chunk) => {
    buf = Buffer.concat([buf, chunk]);
    for (;;) {
      const frame = readFrame(buf);
      if (!frame) break;
      buf = buf.slice(frame.consumed);
      let msg;
      try {
        msg = JSON.parse(frame.body.toString('utf8'));
      } catch (_e) {
        continue;
      }
      const id = msg.id;
      const method = msg.method;
      if (!method) continue;
      Promise.resolve()
        .then(() => handle(msg))
        .then((result) => {
          if (id === undefined || id === null) return; // notification，不响应
          if (result === null) {
            send({ jsonrpc: '2.0', id, error: { code: -32601, message: `Method not found: ${method}` } });
            return;
          }
          send({ jsonrpc: '2.0', id, result });
        })
        .catch((e) => {
          if (id === undefined || id === null) return;
          send({ jsonrpc: '2.0', id, error: { code: -32603, message: String((e && e.message) || e) } });
        });
    }
  });
  process.stdin.resume();
  process.stderr.write(`[gcx-mcp] ready (${SERVER_NAME} ${SERVER_VERSION})\n`);
  const shutdown = () => process.exit(0);
  process.on('SIGINT', shutdown);
  process.on('SIGTERM', shutdown);
}

module.exports = { validateRunArgs, validateApiPath, DeniedError };

if (require.main === module) main();
