// 手机侧 Cordis 插件：让 QQ bot 调用 PC 上的 DeepSeek Harness 跑一个完整 agent 回合。
// Cordis 会把 apply 内注册的工具命名为 plugin__dsh-call__<name>。
//
// 链路：bot → 本插件 → 127.0.0.1:18095（PC 侧 dsh-bridge.mjs，靠 adb reverse 打通）
//       → PC 上 `dsh headless` → 答案回传。
//
// 与 mui-phone 的区别：那个是「bot 操作手机」，这个是「bot 借用 PC 的 DSH 大脑/工具」。
import fs from 'node:fs';

export const meta = {
  name: 'dsh-call',
  description: '把任务交给 PC 上的 DeepSeek Harness 执行并取回结果。',
};

export const tools = [
  {
    name: 'ask',
    description:
      '把任务交给 PC 上的 DSH 执行（它能读写文件、跑命令、查资料），返回最终回答。耗时通常 10~120 秒。',
    parameters: {
      type: 'object',
      properties: {
        prompt: { type: 'string', description: '要 DSH 做的事，写成一句明确的任务。' },
        session_id: {
          type: 'string',
          description: '可选。沿用同一个 DSH 会话继续做，便于多轮衔接；不填则每次全新。',
        },
        timeout_ms: {
          type: 'number',
          description: '可选。等待上限毫秒，默认 180000，范围 5000..600000。',
        },
      },
      required: ['prompt'],
    },
  },
  {
    name: 'health',
    description: '检查 PC 侧 DSH 桥是否在线、是否忙、队列长度。',
    parameters: {
      type: 'object',
      properties: {},
    },
  },
];

const BRIDGE = process.env.DSH_BRIDGE_URL || 'http://127.0.0.1:18095';
const TOKEN_FILE = '/root/.dsh_bridge_token';

// token 优先取环境变量，其次读文件——改 token 只需重写文件 + /reload，不必重启宿主。
function readToken() {
  if (process.env.DSH_BRIDGE_TOKEN) return process.env.DSH_BRIDGE_TOKEN;
  try {
    return fs.readFileSync(TOKEN_FILE, 'utf8').trim();
  } catch {
    return '';
  }
}

function errorMessage(error) {
  if (error && typeof error.message === 'string' && error.message !== '') {
    return error.message;
  }
  return String(error);
}

async function call(path, body, timeoutMs) {
  let response;
  try {
    response = await fetch(BRIDGE + path, {
      method: body === null ? 'GET' : 'POST',
      headers: {
        'Content-Type': 'application/json',
        'X-Dsh-Token': readToken(),
      },
      body: body === null ? undefined : JSON.stringify(body),
      signal: AbortSignal.timeout(timeoutMs),
    });
  } catch (error) {
    if (error && (error.name === 'TimeoutError' || error.name === 'AbortError')) {
      throw new Error(`DSH 桥请求超时（${Math.round(timeoutMs / 1000)} 秒）`);
    }
    throw new Error(`连不上 DSH 桥：${errorMessage(error)}（PC 侧 dsh-bridge 没起或 adb reverse 掉了）`);
  }

  const text = await response.text();
  let data = null;
  if (text !== '') {
    try {
      data = JSON.parse(text);
    } catch {
      throw new Error(`DSH 桥返回非 JSON（HTTP ${response.status}）：${text.slice(0, 200)}`);
    }
  }
  if (!response.ok) {
    throw new Error(data && data.error ? data.error : `HTTP ${response.status}`);
  }
  return data;
}

function clampInt(value, fallback, min, max, name) {
  if (value === undefined || value === null || value === '') return fallback;
  const n = Number(value);
  if (!Number.isInteger(n) || n < min || n > max) {
    throw new Error(`${name} 必须是 ${min}..${max} 的整数`);
  }
  return n;
}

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

export function apply(ctx, api) {
  registerTool(api, 'ask', async (args) => {
    const prompt = typeof args.prompt === 'string' ? args.prompt.trim() : '';
    if (prompt === '') {
      throw new Error('prompt 不能为空');
    }
    if (prompt.length > 8000) {
      throw new Error('prompt 超过 8000 字，请拆小');
    }
    const timeoutMs = clampInt(args.timeout_ms, 180000, 5000, 600000, 'timeout_ms');

    const data = await call(
      '/ask',
      {
        prompt,
        session_id: typeof args.session_id === 'string' ? args.session_id : '',
        timeout_ms: timeoutMs,
      },
      // 桥自己会在 timeout_ms 到点后杀子进程；HTTP 侧再多留 30 秒余量
      timeoutMs + 30000,
    );

    if (!data || data.ok !== true) {
      const detail = data && data.stderr_tail ? data.stderr_tail : '未知错误';
      throw new Error(`DSH 执行失败：${detail}`);
    }
    const answer = String(data.answer || '').trim();
    if (answer === '') {
      throw new Error('DSH 没有返回内容');
    }
    return answer;
  });

  registerTool(api, 'health', async () => {
    const data = await call('/health', null, 10000);
    return JSON.stringify(data);
  });
}
