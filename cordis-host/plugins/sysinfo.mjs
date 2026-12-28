// 第二个示例：系统信息 + 受控 execFile。
import * as os from 'node:os'
import { execFile } from 'node:child_process'

export const meta = {
  name: 'sysinfo',
  description: '手机系统信息与受控 shell 示例',
}

export const tools = [
  {
    name: 'summary',
    description: '返回 uptime、loadavg、总内存、空闲内存、平台和架构',
    parameters: { type: 'object', properties: {}, required: [] },
  },
  {
    name: 'disk_root',
    description: '执行 df -h /root，返回磁盘占用文本',
    parameters: { type: 'object', properties: {}, required: [] },
  },
]

function formatBytes(bytes) {
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  let value = Number(bytes) || 0
  let index = 0
  while (value >= 1024 && index < units.length - 1) {
    value /= 1024
    index += 1
  }
  return `${value.toFixed(1)} ${units[index]}`
}

function formatUptime(seconds) {
  const total = Math.max(0, Math.floor(Number(seconds) || 0))
  const days = Math.floor(total / 86400)
  const hours = Math.floor((total % 86400) / 3600)
  const minutes = Math.floor((total % 3600) / 60)
  const secs = total % 60
  return `${days}天 ${hours}小时 ${minutes}分 ${secs}秒`
}

function runDf() {
  return new Promise((resolve, reject) => {
    execFile('df', ['-h', '/root'], { timeout: 10000, maxBuffer: 1024 * 1024 }, (error, stdout, stderr) => {
      if (error) { reject(new Error(`df 执行失败：${error.message}`)); return }
      const out = String(stdout || '').trim()
      const err = String(stderr || '').trim()
      resolve(err ? `${out}\n${err}` : out)
    })
  })
}

export function apply(ctx, api) {
  api.register('summary', async () => {
    const load = os.loadavg().map((v) => v.toFixed(2)).join(' ')
    return [
      `uptime: ${formatUptime(os.uptime())}`,
      `loadavg: ${load}`,
      `memory: total=${formatBytes(os.totalmem())}, free=${formatBytes(os.freemem())}`,
      `platform: ${os.platform()} ${os.arch()}`,
      `node: ${process.versions.node}`,
    ].join('\n')
  })
  api.register('disk_root', async () => runDf())
}
