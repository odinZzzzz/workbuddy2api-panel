// PC 侧受控 HTTP 桥：手机侧 Cordis 插件通过 adb reverse 的 loopback 端口访问这里。
// 所有 adb 调用都使用 spawn + 参数数组，不经过 shell 解释器。
import http from 'node:http';
import { spawn } from 'node:child_process';
import fs from 'node:fs';

const PORT = readPort(process.env.MUI_BRIDGE_PORT, 18094);
const TOKEN = process.env.MUI_BRIDGE_TOKEN || '';
const ADB_CANDIDATES = [
  'D:\\ai_tool\\platform-tools\\adb.exe',
  'C:\\Users\\Admin\\AppData\\Local\\Android\\Sdk\\platform-tools\\adb.exe',
];
const ADB_PATH = ADB_CANDIDATES.find((item) => fs.existsSync(item)) || ADB_CANDIDATES[0];
const MAX_BODY_BYTES = 1024 * 1024;
const MAX_STDOUT_BYTES = 256 * 1024;
const MAX_SHELL_STDOUT_BYTES = 256 * 1024;
const MAX_STDERR_BYTES = 256 * 1024;
const DEFAULT_TIMEOUT_MS = 20000;
const MAX_TIMEOUT_MS = 120000;
const MAX_SCREENSHOT_BYTES = 16 * 1024 * 1024;
const MAX_UI_XML_BYTES = 2 * 1024 * 1024;

class HttpError extends Error {
  constructor(status, message) {
    super(message);
    this.name = 'HttpError';
    this.status = status;
  }
}

function readPort(value, fallback) {
  if (value === undefined || value === '') {
    return fallback;
  }
  const parsed = Number(value);
  if (!Number.isInteger(parsed) || parsed < 1 || parsed > 65535) {
    throw new Error('MUI_BRIDGE_PORT 必须是 1..65535 的整数');
  }
  return parsed;
}

function isLoopback(address) {
  const value = String(address || '').toLowerCase();
  return value === '127.0.0.1' || value === '::1' || value === '::ffff:127.0.0.1';
}

// token 未设置时只靠 loopback 限制；启动时会打印一次警告。
function isAuthorized(req) {
  if (TOKEN === '') {
    return true;
  }
  const supplied = req.headers['x-mui-token'];
  const value = Array.isArray(supplied) ? supplied[0] || '' : String(supplied || '');
  const expected = Buffer.from(TOKEN, 'utf8');
  const actual = Buffer.from(value, 'utf8');
  return expected.length === actual.length && expected.equals(actual);
}

function sendJson(res, status, payload) {
  if (res.writableEnded) {
    return;
  }
  const body = Buffer.from(JSON.stringify(payload), 'utf8');
  res.writeHead(status, {
    'Content-Type': 'application/json; charset=utf-8',
    'Content-Length': String(body.length),
    'Cache-Control': 'no-store',
    'Access-Control-Allow-Origin': '*',
    'Access-Control-Allow-Methods': 'POST, OPTIONS',
    'Access-Control-Allow-Headers': 'Content-Type, X-MUI-Token',
  });
  res.end(body);
}

async function readJsonBody(req) {
  const chunks = [];
  let total = 0;
  for await (const chunk of req) {
    total += chunk.length;
    if (total > MAX_BODY_BYTES) {
      throw new HttpError(400, '请求体超过 1MB 限制');
    }
    chunks.push(chunk);
  }
  if (total === 0) {
    return {};
  }
  const text = Buffer.concat(chunks).toString('utf8');
  let parsed;
  try {
    parsed = JSON.parse(text);
  } catch {
    throw new HttpError(400, '请求体不是合法 JSON');
  }
  if (parsed === null || typeof parsed !== 'object' || Array.isArray(parsed)) {
    throw new HttpError(400, '请求体必须是 JSON 对象');
  }
  return parsed;
}

function parseTimeout(value) {
  if (value === undefined || value === null || value === '') {
    return DEFAULT_TIMEOUT_MS;
  }
  const parsed = Number(value);
  if (!Number.isInteger(parsed) || parsed < 1 || parsed > MAX_TIMEOUT_MS) {
    throw new HttpError(400, `timeout_ms 必须是 1..${MAX_TIMEOUT_MS} 的整数`);
  }
  return parsed;
}

function parseInteger(value, name, min, max) {
  if (typeof value === 'string' && /^-?\d+$/.test(value.trim())) {
    value = Number(value.trim());
  }
  if (!Number.isInteger(value) || value < min || value > max) {
    throw new HttpError(400, `${name} 必须是 ${min}..${max} 的整数`);
  }
  return value;
}

function validatePackage(value, required) {
  if (value === undefined || value === null || value === '') {
    if (required) {
      throw new HttpError(400, '缺少 pkg');
    }
    return '';
  }
  if (typeof value !== 'string' || !/^[A-Za-z0-9_.:-]+$/.test(value)) {
    throw new HttpError(400, 'pkg 格式不合法');
  }
  return value;
}

function validateDevice(value) {
  if (value === undefined || value === null || value === '') {
    return '';
  }
  if (typeof value !== 'string' || !/^[A-Za-z0-9_.:-]+$/.test(value)) {
    throw new HttpError(400, 'device 格式不合法');
  }
  return value;
}

function validateShellCommand(value) {
  // 注意：这里只校验首词和危险字符，设备端 adb shell 仍会解释参数串。
  if (typeof value !== 'string' || value.trim() === '') {
    throw new HttpError(400, 'cmd 不能为空');
  }
  if (Buffer.byteLength(value, 'utf8') > 8192) {
    throw new HttpError(400, 'cmd 超过 8192 字节限制');
  }
  const trimmed = value.trim();
  // 先拒绝需求列出的分隔符，再按首个词做白名单；不使用 shell 解释器。
  if (/[;&|\x60$<>\r\n\u0000]/.test(value)) {
    throw new HttpError(400, 'cmd 含有禁止的 shell 注入字符');
  }
  const allowed = [
    /^(?:dumpsys|uiautomator|input|pm|am|screencap|getprop|cmd|wm|svc|monkey|id|echo|date|cat|ls|ip|dmesg)(?:\s|$)/,
    /^settings\s+get(?:\s|$)/,
    /^service\s+call(?:\s|$)/,
    /^content\s+query(?:\s|$)/,
  ];
  if (!allowed.some((pattern) => pattern.test(trimmed))) {
    throw new HttpError(400, 'cmd 不在受控 shell 白名单内');
  }
  return trimmed;
}

function shellQuote(value) {
  return `'${String(value).replace(/'/g, "'\\''")}'`;
}

function inputTextValue(value) {
  return String(value).replace(/ /g, '%s');
}

function adbResult(result) {
  const output = {
    ok: result.code === 0,
    code: result.code,
    stdout: result.stdout.toString('utf8'),
    stderr: result.stderr.toString('utf8'),
    elapsed_ms: result.elapsed_ms,
  };
  if (result.stdout_truncated) {
    output.stdout_truncated = true;
  }
  if (result.stderr_truncated) {
    output.stderr_truncated = true;
  }
  return output;
}

function runAdb(args, options = {}) {
  const timeoutMs = options.timeoutMs || DEFAULT_TIMEOUT_MS;
  const maxStdoutBytes = options.maxStdoutBytes || MAX_STDOUT_BYTES;
  const maxStderrBytes = options.maxStderrBytes || MAX_STDERR_BYTES;
  return new Promise((resolve, reject) => {
    const startedAt = Date.now();
    let child;
    try {
      child = spawn(ADB_PATH, args, {
        stdio: ['ignore', 'pipe', 'pipe'],
        windowsHide: true,
      });
    } catch (error) {
      reject(error);
      return;
    }

    let settled = false;
    let timedOut = false;
    let stdoutTotal = 0;
    let stderrTotal = 0;
    const stdoutChunks = [];
    const stderrChunks = [];
    const timer = setTimeout(() => {
      timedOut = true;
      try {
        child.kill('SIGKILL');
      } catch {
        // 进程可能已经结束，忽略 kill 失败。
      }
    }, timeoutMs);

    child.stdout.on('data', (chunk) => {
      stdoutTotal += chunk.length;
      if (stdoutTotal <= maxStdoutBytes) {
        stdoutChunks.push(chunk);
      } else {
        const remaining = maxStdoutBytes - (stdoutTotal - chunk.length);
        if (remaining > 0) {
          stdoutChunks.push(chunk.subarray(0, remaining));
        }
      }
    });

    child.stderr.on('data', (chunk) => {
      stderrTotal += chunk.length;
      if (stderrTotal <= maxStderrBytes) {
        stderrChunks.push(chunk);
      } else {
        const remaining = maxStderrBytes - (stderrTotal - chunk.length);
        if (remaining > 0) {
          stderrChunks.push(chunk.subarray(0, remaining));
        }
      }
    });

    child.on('error', (error) => {
      if (settled) {
        return;
      }
      settled = true;
      clearTimeout(timer);
      reject(error);
    });

    child.on('close', (code, signal) => {
      if (settled) {
        return;
      }
      settled = true;
      clearTimeout(timer);
      const result = {
        code: Number.isInteger(code) ? code : -1,
        signal: signal || '',
        stdout: Buffer.concat(stdoutChunks),
        stderr: Buffer.concat(stderrChunks),
        elapsed_ms: Date.now() - startedAt,
        stdout_truncated: stdoutTotal > maxStdoutBytes,
        stderr_truncated: stderrTotal > maxStderrBytes,
      };
      if (timedOut) {
        const error = new Error(`adb 命令超时（${timeoutMs}ms）`);
        error.adbResult = result;
        reject(error);
        return;
      }
      resolve(result);
    });
  });
}

function runShell(serial, command, options = {}) {
  return runAdb(['-s', serial, 'shell', command], options);
}
// 每次实际调用前重新读取 adb devices，避免 USB/WiFi 切换后缓存到失效序列号。
// 解析 adb devices 的 device 状态行；忽略 unauthorized/offline 等条目。
function parseAdbDevices(stdout) {
  const lines = String(stdout || '').split(/\r?\n/);
  const devices = [];
  for (const line of lines) {
    const match = line.match(/^(\S+)\s+device(?:\s|$)/);
    if (match) {
      devices.push(match[1]);
    }
  }
  return devices;
}

async function getDevice(body = {}) {
  const requested = validateDevice(body.device);
  const result = await runAdb(['devices'], {
    timeoutMs: 10000,
    maxStdoutBytes: 64 * 1024,
  });
  if (result.code !== 0) {
    throw new HttpError(500, `adb devices 失败：${result.stderr.toString('utf8').trim() || `code ${result.code}`}`);
  }
  const devices = parseAdbDevices(result.stdout.toString('utf8'));
  if (requested !== '') {
    if (!devices.includes(requested)) {
      throw new HttpError(500, `设备未连接或不是 device 状态：${requested}`);
    }
    return { serial: requested, devices };
  }
  if (devices.length === 0) {
    throw new HttpError(500, 'adb devices 未发现 device 状态设备');
  }
  // 长期以 WiFi 调试为主：同一台手机同时有 USB/TCP 两条通道时优先 TCP，
  // 否则插拔数据线会让 serial 在任务中途切换。
  const wireless = devices.find((d) => d.includes(':'));
  return { serial: wireless || devices[0], devices };
}

function decodeXml(value) {
  return String(value || '')
    .replace(/&quot;/g, '"')
    .replace(/&apos;/g, "'")
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .replace(/&amp;/g, '&');
}

function parseAttributes(raw) {
  const attributes = {};
  const pattern = /([A-Za-z0-9_.:-]+)\s*=\s*(?:"([^"]*)"|'([^']*)')/g;
  for (const match of raw.matchAll(pattern)) {
    attributes[match[1]] = decodeXml(match[2] !== undefined ? match[2] : match[3]);
  }
  return attributes;
}

function parseUiNodes(xml) {
  const nodes = [];
  const nodePattern = /<node\b([^>]*)>/g;
  for (const match of xml.matchAll(nodePattern)) {
    const attributes = parseAttributes(match[1]);
    const boundsText = attributes.bounds || '';
    const boundsMatch = boundsText.match(/^\[(-?\d+),(-?\d+)\]\[(-?\d+),(-?\d+)\]$/);
    let bounds = [0, 0, 0, 0];
    let center = [0, 0];
    if (boundsMatch) {
      bounds = boundsMatch.slice(1, 5).map((item) => Number(item));
      center = [
        Math.floor((bounds[0] + bounds[2]) / 2),
        Math.floor((bounds[1] + bounds[3]) / 2),
      ];
    }
    nodes.push({
      text: attributes.text || '',
      desc: attributes['content-desc'] || '',
      id: attributes['resource-id'] || '',
      clickable: attributes.clickable === 'true',
      class: attributes.class || '',
      bounds,
      center,
    });
  }
  return nodes;
}

async function handleHealth(body) {
  const { serial } = await getDevice(body);
  return {
    ok: true,
    adb: ADB_PATH,
    device: serial,
    bridge: 'mui-bridge',
  };
}

async function handleShell(body) {
  const command = validateShellCommand(body.cmd);
  const timeoutMs = parseTimeout(body.timeout_ms);
  const { serial } = await getDevice(body);
  const result = await runShell(serial, command, {
    timeoutMs,
    maxStdoutBytes: MAX_SHELL_STDOUT_BYTES,
  });
  return adbResult(result);
}

async function handleUi(body) {
  const { serial } = await getDevice(body);
  const dump = await runShell(serial, 'uiautomator dump /sdcard/window.xml', {
    timeoutMs: 20000,
    maxStdoutBytes: 64 * 1024,
  });
  if (dump.code !== 0) {
    throw new HttpError(500, `uiautomator dump 失败：${dump.stderr.toString('utf8').trim() || dump.stdout.toString('utf8').trim() || `code ${dump.code}`}`);
  }
  const cat = await runShell(serial, 'cat /sdcard/window.xml', {
    timeoutMs: 20000,
    maxStdoutBytes: MAX_UI_XML_BYTES,
  });
  if (cat.code !== 0) {
    throw new HttpError(500, `读取 window.xml 失败：${cat.stderr.toString('utf8').trim() || `code ${cat.code}`}`);
  }
  if (cat.stdout_truncated) {
    throw new HttpError(500, 'window.xml 超过 2MB，已拒绝返回');
  }
  const xml = cat.stdout.toString('utf8');
  if (xml.trim() === '') {
    throw new HttpError(500, 'window.xml 内容为空');
  }
  return {
    ok: true,
    xml,
    nodes: parseUiNodes(xml),
  };
}

async function handleScreenshot(body) {
  const { serial } = await getDevice(body);
  const result = await runAdb(['-s', serial, 'exec-out', 'screencap', '-p'], {
    timeoutMs: 30000,
    maxStdoutBytes: MAX_SCREENSHOT_BYTES,
  });
  if (result.code !== 0) {
    throw new HttpError(500, `screencap 失败：${result.stderr.toString('utf8').trim() || `code ${result.code}`}`);
  }
  if (result.stdout_truncated) {
    throw new HttpError(500, '截图超过 16MB，已拒绝返回');
  }
  const signature = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]);
  if (result.stdout.length < signature.length || !result.stdout.subarray(0, signature.length).equals(signature)) {
    throw new HttpError(500, 'screencap 返回内容不是 PNG');
  }
  return {
    ok: true,
    png_base64: result.stdout.toString('base64'),
    bytes: result.stdout.length,
  };
}

async function handleApps(body) {
  if (body.filter !== undefined && typeof body.filter !== 'string') {
    throw new HttpError(400, 'filter 必须是字符串');
  }
  const filter = typeof body.filter === 'string' ? body.filter.trim().toLowerCase() : '';
  const { serial } = await getDevice(body);
  const result = await runShell(serial, 'pm list packages -3', {
    timeoutMs: 20000,
    maxStdoutBytes: MAX_STDOUT_BYTES,
  });
  if (result.code !== 0) {
    throw new HttpError(500, `pm list packages 失败：${result.stderr.toString('utf8').trim() || `code ${result.code}`}`);
  }
  const packages = result.stdout
    .toString('utf8')
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter((line) => line.startsWith('package:'))
    .map((line) => line.slice('package:'.length))
    .filter((name) => name !== '')
    .filter((name) => filter === '' || name.toLowerCase().includes(filter));
  return {
    ok: true,
    apps: packages,
    count: packages.length,
  };
}

async function handleApp(body) {
  const action = typeof body.action === 'string' ? body.action : '';
  if (!['launch', 'stop', 'current', 'state'].includes(action)) {
    throw new HttpError(400, 'action 必须是 launch/stop/current/state');
  }
  const pkg = validatePackage(body.pkg, action === 'launch' || action === 'stop');
  const { serial } = await getDevice(body);

  if (action === 'launch') {
    const result = await runShell(serial, `monkey -p ${pkg} -c android.intent.category.LAUNCHER 1`, {
      timeoutMs: 20000,
      maxStdoutBytes: MAX_STDOUT_BYTES,
    });
    return { ...adbResult(result), action, pkg };
  }

  if (action === 'stop') {
    const result = await runShell(serial, `am force-stop ${pkg}`, {
      timeoutMs: 20000,
      maxStdoutBytes: MAX_STDOUT_BYTES,
    });
    return { ...adbResult(result), action, pkg };
  }

  // current/state 不构造含 | 的 shell 命令：adb shell 把整串交给设备 sh，管道行为
  // 在不同 adb 版本上不稳定；统一取全量 dumpsys，在 Node 里正则过滤所需行。
  if (action === 'current') {
    const result = await runShell(serial, 'dumpsys activity activities', {
      timeoutMs: 20000,
      maxStdoutBytes: MAX_STDOUT_BYTES,
    });
    const lines = result.stdout.toString('utf8').split(/\r?\n/);
    const hit = lines.find((line) => /topResumedActivity|mResumedActivity|mCurrentFocus/.test(line));
    const current = (hit || '').trim();
    return {
      ok: result.code === 0,
      action,
      current,
      code: result.code,
      elapsed_ms: result.elapsed_ms,
    };
  }

  const keyguard = await runShell(serial, 'dumpsys window', {
    timeoutMs: 20000,
    maxStdoutBytes: MAX_STDOUT_BYTES,
  });
  const power = await runShell(serial, 'dumpsys power', {
    timeoutMs: 20000,
    maxStdoutBytes: MAX_STDOUT_BYTES,
  });
  const keyguardRaw = (keyguard.stdout.toString('utf8').split(/\r?\n/)
    .find((line) => /isKeyguardShowing/.test(line)) || '').trim();
  const powerRaw = (power.stdout.toString('utf8').split(/\r?\n/)
    .find((line) => /mWakefulness/.test(line)) || '').trim();
  const keyguardMatch = keyguardRaw.match(/isKeyguardShowing=(true|false)/i);
  const wakeMatch = powerRaw.match(/mWakefulness=([A-Za-z0-9_]+)/);
  return {
    ok: keyguard.code === 0 && power.code === 0,
    action,
    keyguard_showing: keyguardMatch ? keyguardMatch[1].toLowerCase() === 'true' : null,
    keyguard_raw: keyguardRaw,
    wakefulness: wakeMatch ? wakeMatch[1] : powerRaw,
    wakefulness_raw: powerRaw,
    elapsed_ms: keyguard.elapsed_ms + power.elapsed_ms,
  };
}

async function handleKey(body) {
  if (typeof body.key !== 'string' || !/^[A-Za-z0-9_]+$/.test(body.key)) {
    throw new HttpError(400, 'key 必须是 keyevent 名称或数字');
  }
  const { serial } = await getDevice(body);
  const result = await runShell(serial, `input keyevent ${body.key}`, {
    timeoutMs: 20000,
    maxStdoutBytes: MAX_STDOUT_BYTES,
  });
  return adbResult(result);
}

async function handleTap(body) {
  const x = parseInteger(body.x, 'x', 0, 10000);
  const y = parseInteger(body.y, 'y', 0, 10000);
  const { serial } = await getDevice(body);
  const result = await runShell(serial, `input tap ${x} ${y}`, {
    timeoutMs: 20000,
    maxStdoutBytes: MAX_STDOUT_BYTES,
  });
  return adbResult(result);
}

async function handleSwipe(body) {
  const x1 = parseInteger(body.x1, 'x1', 0, 10000);
  const y1 = parseInteger(body.y1, 'y1', 0, 10000);
  const x2 = parseInteger(body.x2, 'x2', 0, 10000);
  const y2 = parseInteger(body.y2, 'y2', 0, 10000);
  const durationMs = parseInteger(body.duration_ms, 'duration_ms', 0, 60000);
  const { serial } = await getDevice(body);
  const result = await runShell(serial, `input swipe ${x1} ${y1} ${x2} ${y2} ${durationMs}`, {
    timeoutMs: 20000,
    maxStdoutBytes: MAX_STDOUT_BYTES,
  });
  return adbResult(result);
}

async function handleText(body) {
  if (typeof body.text !== 'string' || body.text === '') {
    throw new HttpError(400, 'text 不能为空');
  }
  if (body.text.includes('\u0000')) {
    throw new HttpError(400, 'text 不能包含 NUL');
  }
  if (Buffer.byteLength(body.text, 'utf8') > 16384) {
    throw new HttpError(400, 'text 超过 16KB 限制');
  }
  const { serial } = await getDevice(body);

  if (/^[\x20-\x7E]*$/.test(body.text)) {
    // input text 以 %s 表示空格；其他可打印 ASCII 直接发送。
    const result = await runShell(serial, `input text ${shellQuote(inputTextValue(body.text))}`, {
      timeoutMs: 20000,
      maxStdoutBytes: MAX_STDOUT_BYTES,
    });
    return { ...adbResult(result), method: 'input' };
  }

  const base64 = Buffer.from(body.text, 'utf8').toString('base64');
  let primaryError = null;
  let broadcastResult = null;
  let restoreError = null;
  let restoreResult = null;

  try {
    const imeResult = await runShell(serial, 'ime set com.android.adbkeyboard/.AdbIME', {
      timeoutMs: 10000,
      maxStdoutBytes: MAX_STDOUT_BYTES,
    });
    if (imeResult.code !== 0) {
      throw new Error(`切换 ADBKeyboard 失败：${imeResult.stderr.toString('utf8').trim() || `code ${imeResult.code}`}`);
    }
    broadcastResult = await runShell(serial, `am broadcast -a ADB_INPUT_B64 --es msg ${shellQuote(base64)}`, {
      timeoutMs: 20000,
      maxStdoutBytes: MAX_STDOUT_BYTES,
    });
    if (broadcastResult.code !== 0) {
      throw new Error(`ADBKeyboard 广播失败：${broadcastResult.stderr.toString('utf8').trim() || `code ${broadcastResult.code}`}`);
    }
  } catch (error) {
    primaryError = error;
  } finally {
    try {
      restoreResult = await runShell(serial, 'ime set com.sohu.inputmethod.sogou.xiaomi/.SogouIME', {
        timeoutMs: 10000,
        maxStdoutBytes: MAX_STDOUT_BYTES,
      });
      if (restoreResult.code !== 0) {
        restoreError = new Error(`还原搜狗输入法失败：${restoreResult.stderr.toString('utf8').trim() || `code ${restoreResult.code}`}`);
      }
    } catch (error) {
      restoreError = error;
    }
  }

  if (restoreError) {
    throw new HttpError(500, `输入后还原输入法失败：${restoreError.message}`);
  }
  if (primaryError) {
    throw new HttpError(500, primaryError.message);
  }
  return {
    ...adbResult(broadcastResult),
    method: 'adbkeyboard',
    ime_restored: true,
    restore_elapsed_ms: restoreResult ? restoreResult.elapsed_ms : null,
  };
}

const routes = new Map([
  ['/health', handleHealth],
  ['/shell', handleShell],
  ['/ui', handleUi],
  ['/screenshot', handleScreenshot],
  ['/apps', handleApps],
  ['/app', handleApp],
  ['/key', handleKey],
  ['/tap', handleTap],
  ['/swipe', handleSwipe],
  ['/text', handleText],
]);

const server = http.createServer(async (req, res) => {
  try {
    if (!isLoopback(req.socket.remoteAddress)) {
      sendJson(res, 400, { ok: false, error: '只接受 loopback 来源' });
      return;
    }
    // 浏览器预检不带业务 token；它不执行 adb，只返回 CORS 头。
    if (req.method === 'OPTIONS') {
      sendJson(res, 200, { ok: true });
      return;
    }
    if (!isAuthorized(req)) {
      sendJson(res, 400, { ok: false, error: 'token 无效' });
      return;
    }
    if (req.method !== 'POST') {
      sendJson(res, 400, { ok: false, error: '只支持 POST' });
      return;
    }
    const url = new URL(req.url || '/', 'http://127.0.0.1');
    const handler = routes.get(url.pathname);
    if (!handler) {
      sendJson(res, 400, { ok: false, error: '未知路由' });
      return;
    }
    const body = await readJsonBody(req);
    const payload = await handler(body);
    sendJson(res, 200, payload);
  } catch (error) {
    const status = error instanceof HttpError ? error.status : 500;
    const message = error instanceof Error ? error.message : String(error);
    sendJson(res, status, { ok: false, error: message });
  }
});

server.listen(PORT, '127.0.0.1', () => {
  console.log(`MUI_BRIDGE listening http://127.0.0.1:${PORT}`);
  console.log(`adb: ${ADB_PATH}`);
  if (!fs.existsSync(ADB_PATH)) {
    console.warn('警告：未找到配置的 adb 路径，请检查 platform-tools 安装位置');
  }
  if (TOKEN === '') {
    console.warn('警告：MUI_BRIDGE_TOKEN 未设置，桥仅接受 loopback 请求；建议设置 token');
  }
});

server.on('error', (error) => {
  console.error(`MUI_BRIDGE 启动失败：${error.message}`);
});
