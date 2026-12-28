# Cordis 插件宿主（给手机上的 QQ bot 用）

纯 Node ESM，无构建步骤。只监听 `127.0.0.1:8091`，给 Go 版 QQ bot 提供**动态工具**。

## 为什么是这个形态

- 手机 Termux 没有独立 node，但 QQ 自带 Electron 的 Node 18.18.2；
  `claude-code` 要 Node 22，已另装 `/root/node22`。宿主用 node22 跑（start.sh 里 `PATH` 前置）。
- Cordis 4.0.0-rc.13 已装在 `/root/cordis/node_modules/`，`import('cordis')` 实测可用。
- Go bot 是静态二进制，不引 Node；两者用 HTTP 解耦。

## 文件

| 文件 | 作用 |
|---|---|
| `host.mjs` | HTTP 宿主、插件加载/热重载、Cordis 门面 + Map 兜底 |
| `plugins/hello.mjs` | 最小示例：`greet` |
| `plugins/sysinfo.mjs` | 系统信息 + 受控 shell 示例 |
| `start.sh` | 手机启动/停止（node22 + 1.5G 堆 + setsid） |
| `README.md` | 本文件 |

## HTTP 协议（全部 JSON）

| 方法 | 路径 | 返回 |
|---|---|---|
| GET | `/health` | `{"ok":true,"plugins":N,"tools":N,"node":"...","errors":[],"engineMode":"cordis"}` |
| GET | `/tools` | `[{"name":"plugin__<插件>__<工具>","description":"...","parameters":{...}}]` |
| POST | `/invoke` | `{"name":"...","arguments":{...}}` → `{"ok":true,"result":"字符串"}` / `{"ok":false,"error":"..."}` |
| POST | `/write` | `{"name":"...","code":"JS源码"}` → `{"ok":true,"tools":[...],"error":null}` |
| POST | `/delete` | `{"name":"..."}` → `{"ok":true,"removed":[...],"errors":[]}` |
| POST | `/reload` | `{}` → `{"ok":true,"added":[...],"removed":[...],"errors":[]}` |

**Go bot 靠 `plugin__` 前缀识别动态工具。** 工具名固定为 `plugin__<插件名>__<工具名>`。

`name` 只允许 `[a-zA-Z0-9_-]`，拒绝 `..` / 绝对路径 / 斜杠；覆盖前旧文件备份到 `plugins/.bak/<name>.<时间戳>.mjs`。

## 插件格式

`plugins/<name>.mjs` 必须导出：

```js
export const meta = { name: 'hello', description: '示例' }

export const tools = [
  {
    name: 'greet',
    description: '按 who 返回问候',
    parameters: {
      type: 'object',
      properties: { who: { type: 'string' } },
      required: ['who'],
    },
  },
]

export function apply(ctx, api) {
  api.register('greet', async (args) => `你好，${args.who}`)
}
```

规则：

- `meta.name` 必须等于文件名（去掉 `.mjs`），且符合上面的字符集。
- 只有 `tools[]` 里**声明过**、且 `apply` 里 `register` 过的工具才会暴露到 `/tools`。
  声明了没 register 会记进 `errors`（防止插件偷偷加无 schema 的工具）。
- 插件可通过 `ctx.on('dispose', fn)` 清理资源；reload 时先 dispose 旧的再 import 新的。
- 单个插件语法错/加载失败只记 `errors`，其他插件照常加载，宿主不整体崩。
- `import()` 带 `?t=<时间戳>` 做 cache-busting，改完立刻生效。

## Cordis 与兜底

宿主启动 `new Context()` 作引擎门面，每个插件建子作用域并 `ctx.on('dispose')` 清理。
若 `ctx.plugin` / `ctx.on` 行为不符（rc 版内部 API 可能变），自动降级为纯 Map 管理，
仍保留 Context 实例、仍能热重载。`/health` 的 `engineMode` 字段会告诉你是 `cordis` 还是 `map`。

## 手机启动

```sh
chmod +x /root/cordis/start.sh
/root/cordis/start.sh start
/root/cordis/start.sh status
/root/cordis/start.sh stop
```

start.sh 会：`export PATH=/root/node22/bin:$PATH`、`NODE_OPTIONS=--max-old-space-size=1536`、
`cd /root/cordis`、`setsid` 后台跑、日志写 `cordis-host.log`、pid 写 `cordis-host.pid`。

## curl 验证

```sh
curl -s http://127.0.0.1:8091/health
curl -s http://127.0.0.1:8091/tools

curl -s -X POST http://127.0.0.1:8091/invoke \
  -H 'Content-Type: application/json' \
  -d '{"name":"plugin__hello__greet","arguments":{"who":"手机"}}'

curl -s -X POST http://127.0.0.1:8091/invoke \
  -H 'Content-Type: application/json' \
  -d '{"name":"plugin__sysinfo__summary","arguments":{}}'

curl -s -X POST http://127.0.0.1:8091/reload -H 'Content-Type: application/json' -d '{}'
```

## 与 Go bot 的闭环

```
模型想加能力 → plugin_write(写 .mjs) → 宿主 reload → 新工具出现在 /tools
             → Go bot 每轮 buildTools() 拉一次 → 模型下一条消息就能调
模型想改自己 → claude_code(写码) / rewrite_self(改人设) / restart_self(重启进程)
```

Go 侧工具：`plugin_list` / `plugin_write` / `plugin_delete` / `plugin_reload` / `restart_self` / `claude_code`。
