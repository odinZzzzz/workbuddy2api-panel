import fs from 'node:fs';
import path from 'node:path';

export const meta = { name: 'selfthink-report', description: '每小时自省结束后，向指定管理员私聊报告真实结果。' };
export const tools = [];
export const ADMIN = 941628696;

export function summary(line) {
  if (!line.includes('[selfthink]')) return null;
  if (!/\[selfthink\] (?:完成|本轮结束|待续|失败)/.test(line)) return null;
  const when = line.match(/^\d{4}\/\d{2}\/\d{2} (\d{2}:\d{2}:\d{2})/)?.[1] || '';
  const detail = line.split('[selfthink] ')[1] || '';
  const failed = /试到一半没词了|试了几个办法都没通|失败|待续/.test(detail);
  return `自省汇报 ${when}\n状态：${failed ? '受阻／未完成' : '本轮结束（成果以验证记录为准）'}\n${Array.from(detail).slice(0, 650).join('')}`;
}

export function startReporter({ logFile, stateFile, send, watch = true, onError = console.error }) {
  let cursor = fs.statSync(logFile).size;
  try { cursor = JSON.parse(fs.readFileSync(stateFile, 'utf8')).offset; } catch { /* 首次只跟新记录 */ }
  if (!Number.isSafeInteger(cursor) || cursor < 0) cursor = fs.statSync(logFile).size;
  let closed = false;
  let chain = Promise.resolve();
  function save() {
    fs.mkdirSync(path.dirname(stateFile), { recursive: true });
    fs.writeFileSync(stateFile + '.tmp', JSON.stringify({ offset: cursor }), { mode: 0o600 });
    fs.renameSync(stateFile + '.tmp', stateFile);
  }
  save();
  async function drain() {
    if (closed) return;
    const size = fs.statSync(logFile).size;
    if (size < cursor) cursor = 0;
    const fd = fs.openSync(logFile, 'r');
    const buf = Buffer.alloc(Math.min(256 * 1024, size - cursor));
    try { fs.readSync(fd, buf, 0, buf.length, cursor); } finally { fs.closeSync(fd); }
    let start = 0;
    for (let end = buf.indexOf(10, start); end !== -1; end = buf.indexOf(10, start)) {
      if (closed) return;
      const line = buf.subarray(start, end).toString('utf8');
      const text = summary(line);
      if (text) await send(text); // 失败保留 cursor，后续日志变动再重试
      cursor += end + 1 - start;
      start = end + 1;
      save();
    }
  }
  const tick = () => { chain = chain.then(drain).catch(onError); return chain; };
  const watcher = watch ? fs.watch(logFile, tick) : null;
  watcher?.on('error', onError);
  return { tick, close() { closed = true; watcher?.close(); } };
}

export function apply(ctx) {
  const root = '/root/deploy/qqbot';
  const reporter = startReporter({
    logFile: root + '/qqbot.log',
    stateFile: root + '/data/selfthink-report-cursor.json',
    async send(text) {
      const cfg = JSON.parse(fs.readFileSync(root + '/qqbot.json', 'utf8'));
      if (!(cfg.allowed_users || []).includes(ADMIN)) throw new Error('自省收件人未在私聊白名单');
      const base = String(cfg.onebot_api || 'http://127.0.0.1:8092').replace(/\/$/, '');
      const res = await fetch(base + '/send_private_msg', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', ...(cfg.onebot_token ? { Authorization: 'Bearer ' + cfg.onebot_token } : {}) },
        body: JSON.stringify({ user_id: ADMIN, message: [{ type: 'text', data: { text } }] }),
        signal: AbortSignal.timeout(20000),
      });
      const data = await res.json();
      if (!res.ok || data.status !== 'ok' || data.retcode !== 0) throw new Error('管理员自省汇报发送失败');
    },
    onError(error) { console.error('[selfthink-report]', error.message); },
  });
  ctx.on('dispose', () => reporter.close());
}
