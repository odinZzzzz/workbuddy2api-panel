// 本地验证 dsh-call.mjs：用假 api 捕获注册的工具，直接调 ask/health。
// 不依赖 Cordis 宿主，也不需要手机在线。
import { apply, tools, meta } from './dsh-call.mjs';
import fs from 'node:fs';

// 把 PC 上的 token 喂给插件（手机上是 /root/.dsh_bridge_token）
process.env.DSH_BRIDGE_TOKEN = fs.readFileSync('C:\\Users\\Admin\\.dsh\\dsh-bridge.token', 'utf8').trim();

const registry = new Map();
const api = {
  register(name, fn) {
    registry.set(name, fn);
  },
};

apply({}, api);

console.log('META=' + JSON.stringify(meta));
console.log('DECLARED=' + tools.map((t) => t.name).join(','));
console.log('REGISTERED=' + [...registry.keys()].join(','));

const health = await registry.get('health')({});
console.log('HEALTH=' + health);

const t0 = Date.now();
const answer = await registry.get('ask')({ prompt: '只回答四个字：插件可用' });
console.log(`ASK_ELAPSED=${Date.now() - t0}ms`);
console.log('ASK=' + answer);

// 空 prompt 必须被拦下（返回「操作失败」字符串而不是抛异常）
const empty = await registry.get('ask')({ prompt: '   ' });
console.log('EMPTY_GUARD=' + empty);
