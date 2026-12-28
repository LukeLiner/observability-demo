#!/usr/bin/env node
'use strict';

// 用 Node 内置 https/http 模块而非 fetch：东方财富搜索接口对 undici fetch
// 自动附加的 sec-fetch-* 头敏感，会返回 JSONP 而非纯 JSON，这里与 curl
// 行为保持一致（只带 User-Agent/Accept），确保稳定拿到纯 JSON。
const https = require('https');
const http = require('http');

// ============================================================================
// stock-mcp —— 极简 A 股行情 MCP 服务器（stdio / JSON-RPC 2.0）
//
// 数据源：东方财富公开行情接口（UTF-8 JSON，免费、无需 API key）。
// 运行环境：zcode-runtime 内的 musl node（通过 stock-mcp wrapper 启动，
//           wrapper 会设置 LD_LIBRARY_PATH 指向同目录 libstdc++.so.6）。
// 仅使用 Node 内置能力（全局 fetch 自 Node 18 起可用），零第三方依赖。
// ============================================================================

const SERVER_NAME = 'stock-mcp';
const SERVER_VERSION = '1.0.0';
const PROTOCOL_VERSION = '2024-11-05';
const UA =
  'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120 Safari/537.36';

// ---- 工具定义 ------------------------------------------------------------

const TOOLS = [
  {
    name: 'search_stock',
    description: '按股票名称或代码搜索 A 股，返回匹配的股票列表（代码、名称、市场、secid）。',
    inputSchema: {
      type: 'object',
      properties: {
        keyword: { type: 'string', description: '股票名称或代码，例如「贵州茅台」或「600519」' },
      },
      required: ['keyword'],
    },
  },
  {
    name: 'get_stock_quote',
    description:
      '查询 A 股实时行情：最新价、涨跌额、涨跌幅、今开、最高、最低、昨收、成交量、成交额、换手率、市盈率、市净率、总市值、流通市值。',
    inputSchema: {
      type: 'object',
      properties: {
        code: { type: 'string', description: '6 位 A 股代码，例如「600519」或「000001」' },
      },
      required: ['code'],
    },
  },
];

// ---- 数据访问 ------------------------------------------------------------

function normalizeCode(input) {
  return String(input == null ? '' : input)
    .trim()
    .toLowerCase()
    .replace(/^(sh|sz|bj)/, '')
    .replace(/[^0-9]/g, '');
}

// 根据代码前缀判断东方财富市场前缀：沪市=1，深市/北交所=0
function marketOf(code) {
  if (/^(60|68|90)/.test(code)) return '1';
  return '0';
}

function httpGetJSON(url) {
  return new Promise((resolve, reject) => {
    const mod = url.startsWith('https:') ? https : http;
    const req = mod.get(
      url,
      { headers: { 'User-Agent': UA }, timeout: 10000 },
      (res) => {
        let data = '';
        res.setEncoding('utf8');
        res.on('data', (c) => (data += c));
        res.on('end', () => {
          if (res.statusCode < 200 || res.statusCode >= 300) {
            reject(new Error(`HTTP ${res.statusCode}`));
            return;
          }
          try {
            resolve(JSON.parse(data));
          } catch (e) {
            reject(new Error(`响应不是有效 JSON：${e.message}`));
          }
        });
      }
    );
    req.on('timeout', () => req.destroy(new Error('请求超时')));
    req.on('error', reject);
  });
}

async function searchStocks(keyword) {
  const kw = String(keyword == null ? '' : keyword).trim();
  if (!kw) throw new Error('keyword 不能为空');
  const url =
    'https://search-codetable.eastmoney.com/codetable/search/web?client=web&keyword=' +
    encodeURIComponent(kw) +
    '&pageIndex=1&pageSize=10';
  const json = await httpGetJSON(url);
  const data = (json && json.result) || [];
  // 只保留沪深 A 股（market 1=沪 / 0=深），过滤指数、基金、港股、美股等
  return data
    .filter((it) => it && (it.market === 1 || it.market === 0))
    .map((it) => ({
      code: it.code,
      name: it.shortName,
      market: it.market,
      quoteId: `${it.market}.${it.code}`,
      securityType: it.securityTypeName,
    }));
}

async function fetchQuote(code) {
  const c = normalizeCode(code);
  if (!/^\d{6}$/.test(c)) throw new Error(`无效的股票代码「${code}」，应为 6 位数字`);
  const secid = `${marketOf(c)}.${c}`;
  const fields = 'f43,f44,f45,f46,f47,f48,f57,f58,f60,f169,f170,f171,f162,f167,f168,f116,f117';
  const url = `https://push2.eastmoney.com/api/qt/stock/get?secid=${secid}&fields=${fields}&invt=2&fltt=2`;
  const json = await httpGetJSON(url);
  const d = json && json.data;
  if (!d || !d.f57) throw new Error(`未找到股票 ${c}（secid=${secid}）`);
  return {
    code: d.f57,
    name: d.f58,
    price: d.f43,
    prevClose: d.f60,
    open: d.f46,
    high: d.f44,
    low: d.f45,
    change: d.f169,
    changePct: d.f170,
    amplitude: d.f171,
    volume: d.f47,
    amount: d.f48,
    turnover: d.f168,
    pe: d.f162,
    pb: d.f167,
    totalMarketCap: d.f116,
    floatMarketCap: d.f117,
  };
}

// ---- 展示 ------------------------------------------------------------

// 不依赖 ICU locale 的数字格式化（musl node 可能缺 zh-CN locale 数据）
function fmt(v) {
  if (v === null || v === undefined || v === '-' || v === '') return '-';
  if (typeof v === 'number') {
    const s = Number.isInteger(v) ? String(v) : v.toFixed(2);
    const parts = s.split('.');
    parts[0] = parts[0].replace(/\B(?=(\d{3})+(?!\d))/g, ',');
    return parts.join('.');
  }
  return String(v);
}

function signed(v) {
  const n = Number(v);
  if (Number.isFinite(n) && n > 0) return '+' + fmt(v);
  return fmt(v);
}

function formatQuote(q) {
  return [
    `${q.name}（${q.code}）`,
    `最新价：${fmt(q.price)}`,
    `涨跌额：${signed(q.change)}    涨跌幅：${signed(q.changePct)}%    振幅：${fmt(q.amplitude)}%`,
    `今开：${fmt(q.open)}    最高：${fmt(q.high)}    最低：${fmt(q.low)}    昨收：${fmt(q.prevClose)}`,
    `成交量：${fmt(q.volume)} 手    成交额：${fmt(q.amount)} 元`,
    `换手率：${fmt(q.turnover)}%    市盈率(动)：${fmt(q.pe)}    市净率：${fmt(q.pb)}`,
    `总市值：${fmt(q.totalMarketCap)}    流通市值：${fmt(q.floatMarketCap)}`,
  ].join('\n');
}

// ---- MCP stdio 传输 -----------------------------------------------------

function send(obj) {
  const body = Buffer.from(JSON.stringify(obj), 'utf8');
  process.stdout.write(`Content-Length: ${body.length}\r\n\r\n`);
  process.stdout.write(body);
}

function readFrame(buf) {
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
      let text;
      if (name === 'search_stock') {
        const list = await searchStocks(args.keyword);
        text = list.length
          ? `找到 ${list.length} 个匹配：\n` +
            list.map((s) => `- ${s.code}  ${s.name}（${s.securityType}，secid=${s.quoteId}）`).join('\n')
          : `未找到与「${args.keyword}」匹配的 A 股`;
      } else if (name === 'get_stock_quote') {
        text = formatQuote(await fetchQuote(args.code));
      } else {
        return { content: [{ type: 'text', text: `未知工具：${name}` }], isError: true };
      }
      return { content: [{ type: 'text', text }], isError: false };
    } catch (e) {
      return {
        content: [{ type: 'text', text: `查询失败：${(e && e.message) || e}` }],
        isError: true,
      };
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
  process.stderr.write(`[stock-mcp] ready (${SERVER_NAME} ${SERVER_VERSION})\n`);
  const shutdown = () => process.exit(0);
  process.on('SIGINT', shutdown);
  process.on('SIGTERM', shutdown);
}

main();
