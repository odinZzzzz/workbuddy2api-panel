// 手机侧 Cordis 插件：通过 adb reverse 暴露的 loopback HTTP 桥操作手机。
// Cordis 会把 apply 内注册的工具命名为 plugin__mui-phone__<name>。
export const meta = {
  name: 'mui-phone',
  description: '通过 PC 受控桥读取界面、截屏并执行基础手机操作。',
};

export const tools = [
  {
    name: 'ui',
    description: '读取当前屏幕控件树，返回可点击或有文字的节点及中心坐标。',
    parameters: {
      type: 'object',
      properties: {
        only_interactive: { type: 'boolean', description: '为 true 时只返回 clickable 节点。' },
      },
    },
  },
  {
    name: 'screenshot',
    description: '截取当前屏幕并返回 PNG 的 base64 字符串。',
    parameters: {
      type: 'object',
      properties: {},
    },
  },
  {
    name: 'apps',
    description: '列出手机上的第三方应用包名，可按关键字过滤。',
    parameters: {
      type: 'object',
      properties: {
        filter: { type: 'string', description: '可选的包名关键字，不区分大小写。' },
      },
    },
  },
  {
    name: 'app',
    description: '启动、停止、查询当前应用，或读取锁屏与唤醒状态。',
    parameters: {
      type: 'object',
      properties: {
        action: { type: 'string', enum: ['launch', 'stop', 'current', 'state'], description: '要执行的操作。' },
        pkg: { type: 'string', description: 'launch/stop 时必填的应用包名。' },
      },
      required: ['action'],
    },
  },
  {
    name: 'tap',
    description: '点击屏幕坐标；坐标范围 0..10000。',
    parameters: {
      type: 'object',
      properties: {
        x: { type: 'number', description: '横坐标，0..10000。' },
        y: { type: 'number', description: '纵坐标，0..10000。' },
      },
      required: ['x', 'y'],
    },
  },
  {
    name: 'swipe',
    description: '按起点、终点和持续时间滑动屏幕。',
    parameters: {
      type: 'object',
      properties: {
        x1: { type: 'number', description: '起点横坐标，0..10000。' },
        y1: { type: 'number', description: '起点纵坐标，0..10000。' },
        x2: { type: 'number', description: '终点横坐标，0..10000。' },
        y2: { type: 'number', description: '终点纵坐标，0..10000。' },
        duration_ms: { type: 'number', description: '滑动持续时间，单位毫秒。' },
      },
      required: ['x1', 'y1', 'x2', 'y2', 'duration_ms'],
    },
  },
  {
    name: 'key',
    description: '发送 Android keyevent，支持名称或数字。',
    parameters: {
      type: 'object',
      properties: {
        key: { type: 'string', description: '例如 KEYCODE_HOME、KEYCODE_BACK 或 3。' },
      },
      required: ['key'],
    },
  },
  {
    name: 'text',
    description: '向当前焦点输入文字，非 ASCII 自动走 ADBKeyboard。',
    parameters: {
      type: 'object',
      properties: {
        text: { type: 'string', description: '要输入的文字。' },
      },
      required: ['text'],
    },
  },
  {
    name: 'shell',
    description: '透传受限 adb shell 命令，仅限桥白名单且禁止注入字符。',
    parameters: {
      type: 'object',
      properties: {
        cmd: { type: 'string', description: '单条受控 adb shell 参数串。' },
      },
      required: ['cmd'],
    },
  },
];

const BRIDGE = 'http://127.0.0.1:18094';
const TOKEN = process.env.MUI_BRIDGE_TOKEN || '';
// 统一请求桥；非 200 或桥返回错误时抛出可读错误。
async function call(path, body) {
  let response;
  try {
    response = await fetch(BRIDGE + path, {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        'X-MUI-Token': TOKEN,
      },
      body: JSON.stringify(body),
      signal: AbortSignal.timeout(30000),
    });
  } catch (error) {
    if (error && (error.name === 'TimeoutError' || error.name === 'AbortError')) {
      throw new Error('桥请求超时（30 秒）');
    }
    throw new Error(`无法连接桥：${error && error.message ? error.message : String(error)}`);
  }

  const text = await response.text();
  let data = null;
  if (text !== '') {
    try {
      data = JSON.parse(text);
    } catch {
      if (!response.ok) {
        throw new Error(`桥返回 HTTP ${response.status}：${text.slice(0, 300)}`);
      }
      throw new Error('桥返回了非 JSON 内容');
    }
  }

  if (!response.ok) {
    const message = data && data.error ? data.error : `HTTP ${response.status}`;
    throw new Error(message);
  }
  if (data === null) {
    throw new Error('桥返回内容为空');
  }
  return data;
}

// adb 命令可能以 HTTP 200 返回 ok:false，这里统一转成工具错误。
function ensureOk(data, label) {
  if (!data || data.ok !== true) {
    const detail = data && data.error
      ? data.error
      : data && (data.stderr || data.stdout)
        ? String(data.stderr || data.stdout).trim()
        : `退出码 ${data && data.code !== undefined ? data.code : '未知'}`;
    throw new Error(`${label}失败：${detail}`);
  }
  return data;
}

function errorMessage(error) {
  if (error && typeof error.message === 'string' && error.message !== '') {
    return error.message;
  }
  return String(error);
}

// 所有注册函数都捕获异常并返回字符串，避免 Cordis /invoke 返回 500。
function registerTool(api, name, handler) {
  api.register(name, async (args) => {
    try {
      const input = args && typeof args === 'object' ? args : {};
      return await handler(input);
    } catch (error) {
      return `「操作失败：${errorMessage(error)}」`;
    }
  });
}

function requireInteger(value, name, min, max) {
  const number = typeof value === 'number' ? value : Number(value);
  if (!Number.isInteger(number) || number < min || number > max) {
    throw new Error(`${name} 必须是 ${min}..${max} 的整数`);
  }
  return number;
}

function cleanLine(value, maxLength = 120) {
  const text = String(value === undefined || value === null ? '' : value)
    .replace(/[\u0000-\u001f\u007f]+/g, ' ')
    .replace(/\s+/g, ' ')
    .trim();
  return text.length > maxLength ? `${text.slice(0, maxLength)}...` : text;
}

function formatUi(data, onlyInteractive) {
  const source = Array.isArray(data.nodes) ? data.nodes : [];
  const nodes = source
    .filter((node) => node && typeof node === 'object')
    .filter((node) => node.clickable === true || cleanLine(node.text, 10000) !== '')
    .filter((node) => onlyInteractive !== true || node.clickable === true)
    .slice(0, 80);

  if (nodes.length === 0) {
    return onlyInteractive ? '当前屏幕没有可点击节点。' : '当前屏幕没有可读或可点击节点。';
  }

  return nodes.map((node, index) => {
    const center = Array.isArray(node.center) ? node.center : [0, 0];
    const bounds = Array.isArray(node.bounds) ? node.bounds : [0, 0, 0, 0];
    const text = cleanLine(node.text).replace(/"/g, "'");
    const desc = cleanLine(node.desc).replace(/"/g, "'");
    const id = cleanLine(node.id, 160).replace(/"/g, "'");
    const className = cleanLine(node.class, 160).replace(/"/g, "'");
    return `${index + 1}. center=(${center[0]},${center[1]}) bounds=[${bounds[0]},${bounds[1]},${bounds[2]},${bounds[3]}] clickable=${node.clickable === true} class=${className} text="${text}" desc="${desc}" id="${id}"`;
  }).join('\n');
}

export function apply(ctx, api) {
  registerTool(api, 'ui', async (args) => {
    const data = ensureOk(await call('/ui', {}), '读取界面');
    return formatUi(data, args.only_interactive === true);
  });

  registerTool(api, 'screenshot', async () => {
    const data = ensureOk(await call('/screenshot', {}), '截屏');
    if (typeof data.png_base64 !== 'string' || data.png_base64 === '') {
      throw new Error('桥没有返回 PNG base64');
    }
    return `截图成功，PNG bytes=${data.bytes}\n${data.png_base64}`;
  });

  registerTool(api, 'apps', async (args) => {
    const body = {};
    if (args.filter !== undefined) {
      if (typeof args.filter !== 'string') {
        throw new Error('filter 必须是字符串');
      }
      body.filter = args.filter;
    }
    const data = ensureOk(await call('/apps', body), '列出应用');
    const apps = Array.isArray(data.apps) ? data.apps.filter((item) => typeof item === 'string') : [];
    if (apps.length === 0) {
      return '没有匹配的第三方应用。';
    }
    return `第三方应用 ${apps.length} 个：\n${apps.join('\n')}`;
  });

  registerTool(api, 'app', async (args) => {
    const action = args.action;
    if (!['launch', 'stop', 'current', 'state'].includes(action)) {
      throw new Error('action 必须是 launch/stop/current/state');
    }
    const body = { action };
    if (args.pkg !== undefined && args.pkg !== '') {
      if (typeof args.pkg !== 'string') {
        throw new Error('pkg 必须是字符串');
      }
      body.pkg = args.pkg;
    }
    if ((action === 'launch' || action === 'stop') && !body.pkg) {
      throw new Error(`${action} 需要 pkg`);
    }

    const data = ensureOk(await call('/app', body), `app ${action}`);
    if (action === 'current') {
      return data.current ? `当前前台：${data.current}` : '未能识别当前前台 Activity。';
    }
    if (action === 'state') {
      const keyguard = data.keyguard_showing === null ? '未知' : data.keyguard_showing ? '是' : '否';
      return `锁屏显示：${keyguard}\n唤醒状态：${data.wakefulness || '未知'}`;
    }
    return `应用 ${action} 成功：${body.pkg}\n退出码：${data.code}`;
  });

  registerTool(api, 'tap', async (args) => {
    const x = requireInteger(args.x, 'x', 0, 10000);
    const y = requireInteger(args.y, 'y', 0, 10000);
    ensureOk(await call('/tap', { x, y }), '点击');
    return `已点击 (${x}, ${y})。`;
  });

  registerTool(api, 'swipe', async (args) => {
    const x1 = requireInteger(args.x1, 'x1', 0, 10000);
    const y1 = requireInteger(args.y1, 'y1', 0, 10000);
    const x2 = requireInteger(args.x2, 'x2', 0, 10000);
    const y2 = requireInteger(args.y2, 'y2', 0, 10000);
    const durationMs = requireInteger(args.duration_ms, 'duration_ms', 0, 60000);
    ensureOk(await call('/swipe', { x1, y1, x2, y2, duration_ms: durationMs }), '滑动');
    return `已滑动 (${x1}, ${y1}) -> (${x2}, ${y2})，耗时 ${durationMs}ms。`;
  });

  registerTool(api, 'key', async (args) => {
    if (typeof args.key !== 'string' || !/^[A-Za-z0-9_]+$/.test(args.key)) {
      throw new Error('key 必须是 keyevent 名称或数字');
    }
    ensureOk(await call('/key', { key: args.key }), '发送按键');
    return `已发送按键 ${args.key}。`;
  });

  registerTool(api, 'text', async (args) => {
    if (typeof args.text !== 'string' || args.text === '') {
      throw new Error('text 不能为空');
    }
    const data = ensureOk(await call('/text', { text: args.text }), '输入文字');
    return `文字输入成功（方式：${data.method || '未知'}，耗时 ${data.elapsed_ms}ms）。`;
  });

  registerTool(api, 'shell', async (args) => {
    if (typeof args.cmd !== 'string' || args.cmd.trim() === '') {
      throw new Error('cmd 不能为空');
    }
    const data = ensureOk(await call('/shell', { cmd: args.cmd }), 'shell 命令');
    const parts = [`退出码：${data.code}`, `耗时：${data.elapsed_ms}ms`];
    const stdout = String(data.stdout || '').trim();
    const stderr = String(data.stderr || '').trim();
    if (stdout !== '') {
      parts.push(`stdout:\n${stdout}`);
    }
    if (stderr !== '') {
      parts.push(`stderr:\n${stderr}`);
    }
    if (data.stdout_truncated || data.stderr_truncated) {
      parts.push('注意：输出已按桥限制截断。');
    }
    return parts.join('\n');
  });
}
