// PC 侧 DSH 桥：手机侧（QQ bot / Cordis 插件）通过 adb reverse 的 loopback 端口
// 让 bot 调用本机 DeepSeek Harness 跑一个完整 agent 回合。
//
// 链路：bot → Cordis 插件 dsh-call.mjs → 127.0.0.1:18095（本文件）
//       → spawn `dsh headless` → 回答回传。
//
// 设计约束（都是踩过的坑）：
// 1) 不走 dsh.cmd，直接 spawn Electron 可执行 + ELECTRON_RUN_AS_NODE=1 跑 cli.js
//    —— Windows 上 spawn 无法直接执行 .cmd，走 shell 又会引入引号/注入问题。
// 2) 任务用 **stdin** 传（task 传 `-`），不拼命令行：中文/引号/换行/超长都安全。
// 3) headless 默认回落到 deepseek-official，那个 key 额度不足，必须 `--patch`
//    覆盖成 workbuddy 网关（同桌面端）。
// 4) 串行队列：一次 DSH 回合 3~60s，并发会互相抢内存和额度。
import http from 'node:http';
import { spawn } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import crypto from 'node:crypto';

const PORT = readPort(process.env.DSH_BRIDGE_PORT, 18095);
const HOST = '127.0.0.1';
const DSH_HOME = process.env.DSH_HOME || path.join(os.homedir(), '.dsh');
const TOKEN_FILE = path.join(DSH_HOME, 'dsh-bridge.token');
const CRED_FILE = path.join(DSH_HOME, '.credentials.yaml');

const DSH_EXE = process.env.DSH_EXE || 'D:\\ai_tool\\dsh\\DeepSeek Harness.exe';
const DSH_CLI_JS =
  process.env.DSH_CLI_JS ||
  'D:\\ai_tool\\dsh\\resources\\app.asar\\dsh\\node_modules\\@deepseek-ai\\dsh-desktop-host\\lib\\cli.js';
const PATCH_FILE =
  process.env.DSH_BRIDGE_PATCH || path.join(path.dirname(new URL(import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')), 'dsh-headless-workbuddy.yml');

const MAX_BODY_BYTES = 256 * 1024;
const MAX_PROMPT_CHARS = 8000;
const MAX_STDOUT_BYTES = 256 * 1024;
const MAX_STDERR_BYTES = 64 * 1024;
const DEFAULT_TIMEOUT_MS = 180000;
const MAX_TIMEOUT_MS = 600000;
const MAX_QUEUE = 8;

const TOKEN = loadOrCreateToken();

class HttpError extends Error {
  constructor(status, message) {
    super(message);
    this.name = 'HttpError';
    this.status = status;
  }
}

function readPort(value, fallback) {
  if (value === undefined || value === '') return fallback;
  const parsed = Number(value);
  if (!Number.isInteger(parsed) || parsed < 1 || parsed > 65535) {
    throw new Error('DSH_BRIDGE_PORT 必须是 1..65535 的整数');
  }
  return parsed;
}

// token 落在 ~/.dsh/dsh-bridge.token（600），首次启动自动生成；
// 手机侧从 /root/.dsh_bridge_token 读同一串，不进仓库。
function loadOrCreateToken() {
  try {
    const existing = fs.readFileSync(TOKEN_FILE, 'utf8').trim();
    if (existing.length >= 16) return existing;
  } catch {
    /* 不存在就生成 */
  }
  const fresh = crypto.randomBytes(24).toString('base64url');
  fs.mkdirSync(path.dirname(TOKEN_FILE), { recursive: true });
  fs.writeFileSync(TOKEN_FILE, fresh + '\n', { mode: 0o600 });
  return fresh;
}

// 从凭据文件里取网关密钥。只读、不打印；取不到就让子进程自己去报错。
function loadCredential(name) {
  if (process.env[name]) return process.env[name];
  try {
    const raw = fs.readFileSync(CRED_FILE, 'utf8');
    const m = raw.match(new RegExp(name + ':\\s*(\\S+)'));
    if (m) return m[1];
  } catch {
    /* 凭据不可读时留空 */
  }
  return '';
}

const GATEWAY_ENV = {
  WORKBUDDY_API_KEY: loadCredential('WORKBUDDY_API_KEY'),
  DEEPSEEK_API_KEY: loadCredential('DEEPSEEK_API_KEY'),
};

function isLoopback(address) {
  const value = String(address || '').toLowerCase();
  return value === '127.0.0.1' || value === '::1' || value === '::ffff:127.0.0.1';
}

function isAuthorized(req) {
  const supplied = req.headers['x-dsh-token'] || '';
  const auth = req.headers['authorization'] || '';
  const bearer = auth.toLowerCase().startsWith('bearer ') ? auth.slice(7).trim() : '';
  const given = supplied || bearer;
  if (!given) return false;
  const a = Buffer.from(String(given), 'utf8');
  const b = Buffer.from(TOKEN, 'utf8');
  return a.length === b.length && crypto.timingSafeEqual(a, b);
}

function sendJson(res, status, payload) {
  const body = Buffer.from(JSON.stringify(payload), 'utf8');
  res.writeHead(status, {
    'Content-Type': 'application/json; charset=utf-8',
    'Content-Length': body.length,
    'Access-Control-Allow-Origin': 'http://127.0.0.1',
    'Access-Control-Allow-Headers': 'Content-Type, X-Dsh-Token, Authorization',
  });
  res.end(body);
}

function readJsonBody(req) {
  return new Promise((resolve, reject) => {
    const chunks = [];
    let size = 0;
    req.on('data', (chunk) => {
      size += chunk.length;
      if (size > MAX_BODY_BYTES) {
        reject(new HttpError(413, `请求体超过 ${MAX_BODY_BYTES} 字节`));
        req.destroy();
        return;
      }
      chunks.push(chunk);
    });
    req.on('end', () => {
      if (chunks.length === 0) return resolve({});
      try {
        resolve(JSON.parse(Buffer.concat(chunks).toString('utf8')));
      } catch (err) {
        reject(new HttpError(400, `JSON 解析失败: ${err.message}`));
      }
    });
    req.on('error', reject);
  });
}

function clampInt(value, fallback, min, max, name) {
  if (value === undefined || value === null || value === '') return fallback;
  const n = Number(value);
  if (!Number.isInteger(n) || n < min || n > max) {
    throw new HttpError(400, `${name} 必须是 ${min}..${max} 的整数`);
  }
  return n;
}

// ---- 串行队列：一次只跑一个 DSH 回合 ----
let running = false;
let pending = 0;
let tail = Promise.resolve();

function enqueue(task) {
  if (pending >= MAX_QUEUE) {
    return Promise.reject(new HttpError(429, `队列已满（${MAX_QUEUE}），稍后再试`));
  }
  pending += 1;
  const run = tail.then(async () => {
    running = true;
    try {
      return await task();
    } finally {
      running = false;
      pending -= 1;
    }
  });
  // 无论成败都推进队尾，避免一次失败卡死整条队列
  tail = run.then(
    () => undefined,
    () => undefined,
  );
  return run;
}

function clip(buf, limit) {
  if (buf.length <= limit) return buf.toString('utf8');
  return buf.subarray(0, limit).toString('utf8') + `\n…（已截断，原始 ${buf.length} 字节）`;
}

// 核心：跑一次 dsh headless，任务从 stdin 进，答案从 stdout 出。
function runHeadless({ prompt, sessionId, permissionMode, approvalPolicy, timeoutMs, cwd }) {
  return new Promise((resolve, reject) => {
    const args = ['--expose-internals', DSH_CLI_JS, 'headless'];
    if (fs.existsSync(PATCH_FILE)) args.push('--patch', PATCH_FILE);
    if (sessionId) args.push('--session-id', sessionId);
    if (permissionMode) args.push('--permission-mode', permissionMode);
    args.push('--approval-policy', approvalPolicy || 'never');
    args.push('-'); // 任务走 stdin

    const env = {
      ...process.env,
      ELECTRON_RUN_AS_NODE: '1',
      ...Object.fromEntries(Object.entries(GATEWAY_ENV).filter(([, v]) => v)),
    };

    const started = Date.now();
    const child = spawn(DSH_EXE, args, {
      cwd: cwd || process.cwd(),
      env,
      windowsHide: true,
      stdio: ['pipe', 'pipe', 'pipe'],
    });

    const outChunks = [];
    const errChunks = [];
    let outLen = 0;
    let errLen = 0;
    let settled = false;

    const timer = setTimeout(() => {
      if (settled) return;
      settled = true;
      try {
        child.kill('SIGKILL');
      } catch {
        /* 已退出 */
      }
      reject(new HttpError(504, `DSH 回合超时（${timeoutMs}ms）`));
    }, timeoutMs);

    child.stdout.on('data', (c) => {
      outLen += c.length;
      if (outLen <= MAX_STDOUT_BYTES) outChunks.push(c);
    });
    child.stderr.on('data', (c) => {
      errLen += c.length;
      if (errLen <= MAX_STDERR_BYTES) errChunks.push(c);
    });

    child.on('error', (err) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      reject(new HttpError(500, `无法启动 DSH: ${err.message}`));
    });

    child.on('close', (code) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      const answer = clip(Buffer.concat(outChunks), MAX_STDOUT_BYTES).trim();
      const stderr = clip(Buffer.concat(errChunks), MAX_STDERR_BYTES).trim();
      resolve({
        ok: code === 0,
        answer,
        exit_code: code,
        elapsed_ms: Date.now() - started,
        stderr_tail: stderr ? stderr.split('\n').slice(-6).join('\n') : '',
      });
    });

    // 用 stdin 送任务：不受命令行长度/引号限制
    try {
      child.stdin.write(prompt, 'utf8');
      child.stdin.end();
    } catch (err) {
      if (!settled) {
        settled = true;
        clearTimeout(timer);
        reject(new HttpError(500, `写入任务失败: ${err.message}`));
      }
    }
  });
}

const server = http.createServer(async (req, res) => {
  try {
    if (!isLoopback(req.socket.remoteAddress)) {
      throw new HttpError(403, '只接受 loopback 连接');
    }
    const url = new URL(req.url || '/', `http://${HOST}:${PORT}`);

    if (req.method === 'GET' && url.pathname === '/health') {
      // health 不鉴权：手机侧要先探活再决定是否调，免得每次白跑一次 DSH
      return sendJson(res, 200, {
        ok: true,
        busy: running,
        queued: pending,
        patch: fs.existsSync(PATCH_FILE) ? path.basename(PATCH_FILE) : null,
        dsh: fs.existsSync(DSH_EXE) ? 'present' : 'missing',
        gateway_key: GATEWAY_ENV.WORKBUDDY_API_KEY ? 'set' : 'missing',
      });
    }

    if (!isAuthorized(req)) {
      throw new HttpError(401, 'token 无效');
    }

    if (req.method === 'POST' && url.pathname === '/ask') {
      const body = await readJsonBody(req);
      const prompt = typeof body.prompt === 'string' ? body.prompt.trim() : '';
      if (!prompt) throw new HttpError(400, 'prompt 不能为空');
      if (prompt.length > MAX_PROMPT_CHARS) {
        throw new HttpError(413, `prompt 超过 ${MAX_PROMPT_CHARS} 字`);
      }
      const timeoutMs = clampInt(body.timeout_ms, DEFAULT_TIMEOUT_MS, 5000, MAX_TIMEOUT_MS, 'timeout_ms');
      const result = await enqueue(() =>
        runHeadless({
          prompt,
          sessionId: typeof body.session_id === 'string' ? body.session_id : '',
          permissionMode: typeof body.permission_mode === 'string' ? body.permission_mode : '',
          approvalPolicy: typeof body.approval_policy === 'string' ? body.approval_policy : 'never',
          timeoutMs,
          cwd: typeof body.cwd === 'string' && body.cwd ? body.cwd : '',
        }),
      );
      return sendJson(res, result.ok ? 200 : 502, result);
    }

    throw new HttpError(404, `未知路由 ${req.method} ${url.pathname}`);
  } catch (err) {
    const status = err instanceof HttpError ? err.status : 500;
    sendJson(res, status, { ok: false, error: err.message });
  }
});

server.listen(PORT, HOST, () => {
  console.log(`[dsh-bridge] listening on http://${HOST}:${PORT}`);
  console.log(`[dsh-bridge] token file: ${TOKEN_FILE}`);
  console.log(`[dsh-bridge] patch: ${fs.existsSync(PATCH_FILE) ? PATCH_FILE : '（缺失，headless 会回落到官方 key）'}`);
  console.log(`[dsh-bridge] dsh: ${fs.existsSync(DSH_EXE) ? DSH_EXE : '缺失'}`);
  console.log(`[dsh-bridge] gateway key: ${GATEWAY_ENV.WORKBUDDY_API_KEY ? '已加载' : '缺失'}`);
});

for (const sig of ['SIGINT', 'SIGTERM']) {
  process.on(sig, () => {
    server.close(() => process.exit(0));
  });
}
