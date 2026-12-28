#!/usr/bin/env node
// Cordis 插件宿主：纯 ESM，只监听 127.0.0.1:8091。
import http from 'node:http'
import fs from 'node:fs/promises'
import path from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'

const HOST = '127.0.0.1'
const PORT = 8091
const ROOT_DIR = path.dirname(fileURLToPath(import.meta.url))
const PLUGIN_DIR = path.join(ROOT_DIR, 'plugins')
const BAK_DIR = path.join(PLUGIN_DIR, '.bak')
const PLUGIN_NAME_RE = /^[A-Za-z0-9_-]+$/
const BODY_LIMIT = 2 * 1024 * 1024
const APPLY_TIMEOUT_MS = 30000
const WRAPPER_WAIT_MS = 50

let rootCtx = null
let engineError = null
let engineMode = 'map'
let server = null
let shuttingDown = false
let importSeq = 0
let state = { plugins: new Map(), tools: new Map(), errors: [] }
let mutationTail = Promise.resolve()

class RequestError extends Error {
  constructor(message, statusCode = 400) {
    super(message)
    this.statusCode = statusCode
  }
}

function logInfo(...args) {
  console.log(`[${new Date().toISOString()}]`, ...args)
}

function logWarn(...args) {
  console.warn(`[${new Date().toISOString()}]`, ...args)
}

function logError(...args) {
  console.error(`[${new Date().toISOString()}]`, ...args)
}

function formatError(error) {
  if (error && typeof error === 'object' && 'message' in error) {
    const text = String(error.message || error)
    return text.length > 1000 ? `${text.slice(0, 1000)}…` : text
  }
  try {
    return String(error)
  } catch {
    return '未知错误'
  }
}

function isObject(value) {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
}

function isValidPluginName(name) {
  return typeof name === 'string' && name.length > 0 && name.length <= 128 && PLUGIN_NAME_RE.test(name)
}

function pluginPath(name) {
  if (!isValidPluginName(name)) {
    throw new RequestError('插件名只允许 [a-zA-Z0-9_-]，且不能包含路径分隔符')
  }
  const file = path.resolve(PLUGIN_DIR, `${name}.mjs`)
  const relative = path.relative(PLUGIN_DIR, file)
  if (relative.startsWith('..') || path.isAbsolute(relative)) {
    throw new RequestError('拒绝路径穿越')
  }
  return file
}

function delay(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms))
}

function withTimeout(promise, ms, message) {
  let timer = null
  const timeout = new Promise((_, reject) => {
    timer = setTimeout(() => reject(new Error(message)), ms)
  })
  return Promise.race([promise, timeout]).finally(() => {
    if (timer) clearTimeout(timer)
  })
}

function createDeferred() {
  let resolve
  let reject
  const promise = new Promise((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

async function initEngine() {
  try {
    const cordis = await import('cordis')
    if (typeof cordis.Context !== 'function') {
      throw new Error('cordis 未导出 Context')
    }
    rootCtx = new cordis.Context()
    engineMode = 'cordis'
    return null
  } catch (error) {
    rootCtx = null
    engineMode = 'map'
    return `cordis 初始化失败，已启用 Map 兜底：${formatError(error)}`
  }
}

function getDisposeMethod(scope) {
  if (!scope) return null
  for (const key of ['dispose', 'stop', 'close']) {
    try {
      if (typeof scope[key] === 'function') {
        return () => scope[key]()
      }
    } catch {
      // 忽略读取失败的属性，继续尝试下一个。
    }
  }
  for (const symbol of [Symbol.dispose, Symbol.asyncDispose]) {
    try {
      if (typeof symbol === 'symbol' && typeof scope[symbol] === 'function') {
        return () => scope[symbol]()
      }
    } catch {
      // 忽略读取失败的符号方法。
    }
  }
  return null
}

async function disposeScope(scope) {
  const dispose = getDisposeMethod(scope)
  if (!dispose) return false
  await dispose()
  return true
}

function cleanupEntry(entry) {
  if (entry.cleaned) return
  entry.cleaned = true
  for (const fullName of entry.fullNames) {
    const tool = entry.state.tools.get(fullName)
    if (tool && tool.entry === entry) entry.state.tools.delete(fullName)
  }
  entry.fullNames.clear()
  entry.fns.clear()
}

async function disposeEntry(entry) {
  let error = null
  if (entry.scope) {
    try {
      await disposeScope(entry.scope)
    } catch (cause) {
      error = formatError(cause)
    }
  }
  if (entry.facade) {
    try {
      await entry.facade.dispose()
    } catch (cause) {
      if (!error) error = formatError(cause)
    }
  }
  cleanupEntry(entry)
  return error
}

function makeFallbackContext() {
  const listeners = new Map()
  const base = rootCtx
  const target = base || {}
  const on = (event, handler) => {
    if (typeof handler !== 'function') throw new Error('事件处理器必须是函数')
    if (event === 'dispose') {
      if (!listeners.has(event)) listeners.set(event, new Set())
      listeners.get(event).add(handler)
      return () => listeners.get(event)?.delete(handler)
    }
    if (typeof target.on !== 'function') {
      throw new Error(`ctx.on('${event}') 不可用`)
    }
    const off = target.on(event, handler)
    if (typeof off === 'function') return off
    if (off && typeof off.dispose === 'function') return () => off.dispose()
    return off
  }
  let dispose = async () => {}
  const proxy = new Proxy(target, {
    get(obj, prop) {
      if (prop === 'on') return on
      if (prop === 'dispose') return () => dispose()
      if (prop === 'then') return undefined
      const value = Reflect.get(obj, prop, obj)
      return typeof value === 'function' ? value.bind(obj) : value
    },
    set(obj, prop, value) {
      obj[prop] = value
      return true
    },
  })
  dispose = async () => {
    for (const set of listeners.values()) {
      for (const handler of [...set]) {
        try {
          await handler()
        } catch (error) {
          logWarn('Map 兜底 dispose 回调失败：', formatError(error))
        }
      }
    }
    listeners.clear()
  }
  return proxy
}

async function tryCordis(apply, api, cleanup) {
  if (!rootCtx || typeof rootCtx.plugin !== 'function') {
    return { compatError: new Error('ctx.plugin 不可用'), applyStarted: false }
  }

  const deferred = createDeferred()
  let applyCalled = false
  let hookOk = false
  let applyStarted = false
  let applyError = null
  let compatError = null
  let pluginThrow = null
  let scope = null

  const wrapper = (pluginCtx) => {
    applyCalled = true
    if (!pluginCtx || typeof pluginCtx.on !== 'function') {
      compatError = new Error("插件上下文没有 ctx.on('dispose')")
      deferred.reject(compatError)
      throw compatError
    }
    try {
      pluginCtx.on('dispose', cleanup)
      hookOk = true
    } catch (error) {
      compatError = error
      deferred.reject(error)
      throw error
    }

    let result
    try {
      applyStarted = true
      result = apply(pluginCtx, api)
    } catch (error) {
      applyError = error
      deferred.reject(error)
      throw error
    }
    Promise.resolve(result).then(
      () => deferred.resolve(),
      (error) => {
        applyError = error
        deferred.reject(error)
      },
    )
    return result
  }

  try {
    let returned = rootCtx.plugin(wrapper)
    if (returned && typeof returned.then === 'function') returned = await returned
    scope = returned
  } catch (error) {
    pluginThrow = error
  }

  if (applyCalled) {
    try {
      await withTimeout(deferred.promise, APPLY_TIMEOUT_MS, '插件 apply 超时')
    } catch (error) {
      if (!applyError && !compatError) applyError = error
    }
  } else {
    await delay(WRAPPER_WAIT_MS)
  }

  if (!applyCalled) {
    return {
      compatError: pluginThrow || new Error('ctx.plugin 未执行插件函数'),
      applyStarted,
      scope,
      pluginThrow,
    }
  }
  if (compatError) return { compatError, applyStarted, scope, pluginThrow }
  if (applyError) return { pluginError: applyError, applyStarted, scope, pluginThrow }
  if (pluginThrow) return { compatError: pluginThrow, applyStarted, scope, pluginThrow }
  if (!hookOk) return { compatError: new Error("ctx.on('dispose') 未注册"), applyStarted, scope, pluginThrow }
  if (!getDisposeMethod(scope)) {
    return { compatError: new Error('ctx.plugin 返回值没有 dispose/stop'), applyStarted, scope, pluginThrow }
  }
  return { scope, applyStarted }
}

async function tryMap(apply, api, cleanup) {
  const facade = makeFallbackContext()
  try {
    facade.on('dispose', cleanup)
    const result = await withTimeout(
      Promise.resolve().then(() => apply(facade, api)),
      APPLY_TIMEOUT_MS,
      '插件 apply 超时',
    )
    return { facade, result, error: null }
  } catch (error) {
    try {
      await facade.dispose()
    } catch {
      // 清理失败不影响返回原始加载错误。
    }
    return { facade, result: null, error }
  }
}

function validatePluginModule(mod, baseName) {
  const errors = []
  const meta = mod && mod.meta
  if (!isObject(meta)) {
    return { fatal: true, errors: [`[${baseName}.mjs] meta 必须是对象`] }
  }
  if (!isValidPluginName(meta.name)) {
    return { fatal: true, errors: [`[${baseName}.mjs] meta.name 只允许 [a-zA-Z0-9_-]`] }
  }
  if (meta.name !== baseName) {
    return { fatal: true, errors: [`[${baseName}.mjs] meta.name 必须与文件名一致，当前为 ${meta.name}`] }
  }
  if (typeof mod.apply !== 'function') {
    return { fatal: true, errors: [`[${baseName}.mjs] 缺少 apply(ctx, api) 函数`] }
  }

  const declarations = new Map()
  if (!Array.isArray(mod.tools)) {
    errors.push(`[${baseName}.mjs] tools 必须是数组`)
  } else {
    for (let index = 0; index < mod.tools.length; index += 1) {
      const decl = mod.tools[index]
      if (!isObject(decl)) {
        errors.push(`[${baseName}.mjs] tools[${index}] 必须是对象`)
        continue
      }
      if (typeof decl.name !== 'string' || decl.name.length === 0) {
        errors.push(`[${baseName}.mjs] tools[${index}].name 必须是非空字符串`)
        continue
      }
      if (declarations.has(decl.name)) {
        errors.push(`[${baseName}.mjs] 工具 ${decl.name} 重复声明`)
        continue
      }
      if (!isObject(decl.parameters)) {
        errors.push(`[${baseName}.mjs] 工具 ${decl.name} 的 parameters 必须是对象`)
        continue
      }
      try {
        JSON.stringify(decl.parameters)
      } catch (error) {
        errors.push(`[${baseName}.mjs] 工具 ${decl.name} 的 parameters 不能序列化：${formatError(error)}`)
        continue
      }
      declarations.set(decl.name, {
        name: decl.name,
        description: typeof decl.description === 'string' ? decl.description : '',
        parameters: decl.parameters,
      })
    }
  }

  return {
    fatal: false,
    meta: {
      name: meta.name,
      description: typeof meta.description === 'string' ? meta.description : '',
    },
    declarations,
    errors,
  }
}

async function importFresh(file) {
  importSeq += 1
  const url = `${pathToFileURL(file).href}?t=${Date.now()}&n=${importSeq}`
  return import(url)
}

async function loadPluginFile(file, targetState) {
  const baseName = path.basename(file, '.mjs')
  let mod
  try {
    mod = await importFresh(file)
  } catch (error) {
    return { entry: null, errors: [`[${baseName}.mjs] 加载失败：${formatError(error)}`] }
  }

  const validated = validatePluginModule(mod, baseName)
  const errors = [...validated.errors]
  if (validated.fatal) return { entry: null, errors }
  if (targetState.plugins.has(validated.meta.name)) {
    errors.push(`[${baseName}.mjs] 插件名 ${validated.meta.name} 重复`)
    return { entry: null, errors }
  }

  const entry = {
    name: validated.meta.name,
    file,
    meta: validated.meta,
    declarations: validated.declarations,
    fns: new Map(),
    fullNames: new Set(),
    registrationErrors: [],
    scope: null,
    facade: null,
    mode: 'map',
    cleaned: false,
    state: targetState,
  }

  const api = {
    register(name, fn) {
      if (entry.cleaned) throw new Error('插件已经 dispose，不能再 register')
      if (typeof name !== 'string' || name.length === 0) {
        entry.registrationErrors.push('api.register 的工具名必须是非空字符串')
        return
      }
      if (typeof fn !== 'function') {
        entry.registrationErrors.push(`工具 ${name} 的注册值必须是函数`)
        return
      }
      if (entry.fns.has(name)) {
        entry.registrationErrors.push(`工具 ${name} 重复 register`)
        return
      }
      entry.fns.set(name, fn)
    },
  }

  const cleanup = () => cleanupEntry(entry)
  let result
  try {
    result = await tryCordis(mod.apply, api, cleanup)
  } catch (error) {
    result = { compatError: error, applyStarted: false }
  }

  if (result.pluginError) {
    if (result.scope) {
      try {
        await disposeScope(result.scope)
      } catch {
        // 清理失败不影响原始加载错误。
      }
    }
    cleanupEntry(entry)
    errors.push(`[${baseName}.mjs] 加载失败：${formatError(result.pluginError)}`)
    return { entry: null, errors }
  }

  if (result.compatError) {
    logWarn(`插件 ${baseName} 使用 Map 兜底：${formatError(result.compatError)}`)
    if (result.scope) {
      try {
        await disposeScope(result.scope)
      } catch {
        // 继续用 Map 重试。
      }
    }
    cleanupEntry(entry)
    entry.cleaned = false
    entry.fns = new Map()
    entry.fullNames.clear()
    entry.registrationErrors = []
    entry.scope = null
    entry.facade = null

    const mapResult = await tryMap(mod.apply, api, cleanup)
    if (mapResult.error) {
      cleanupEntry(entry)
      errors.push(`[${baseName}.mjs] 加载失败：${formatError(mapResult.error)}`)
      return { entry: null, errors }
    }
    entry.mode = 'map'
    entry.facade = mapResult.facade
  } else {
    entry.mode = 'cordis'
    entry.scope = result.scope
  }

  for (const message of entry.registrationErrors) {
    errors.push(`[${baseName}.mjs] ${message}`)
  }

  for (const registeredName of entry.fns.keys()) {
    if (!entry.declarations.has(registeredName)) {
      errors.push(`[${baseName}.mjs] register 了未声明工具 ${registeredName}`)
    }
  }

  for (const [toolName, declaration] of entry.declarations) {
    const fn = entry.fns.get(toolName)
    if (!fn) {
      errors.push(`[${baseName}.mjs] 工具 ${toolName} 已声明但未 register`)
      continue
    }
    const fullName = `plugin__${entry.name}__${toolName}`
    if (targetState.tools.has(fullName)) {
      errors.push(`[${baseName}.mjs] 工具名冲突：${fullName}`)
      continue
    }
    targetState.tools.set(fullName, {
      name: fullName,
      description: declaration.description,
      parameters: declaration.parameters,
      fn,
      entry,
      localName: toolName,
    })
    entry.fullNames.add(fullName)
  }

  targetState.plugins.set(entry.name, entry)
  return { entry, errors }
}

async function ensureDirs() {
  await fs.mkdir(PLUGIN_DIR, { recursive: true })
  await fs.mkdir(BAK_DIR, { recursive: true })
}

async function listPluginFiles() {
  const entries = await fs.readdir(PLUGIN_DIR, { withFileTypes: true })
  return entries
    .filter((entry) => entry.isFile() && entry.name.endsWith('.mjs') && !entry.name.startsWith('.'))
    .map((entry) => path.join(PLUGIN_DIR, entry.name))
    .sort()
}

async function nextBackupPath(name) {
  await fs.mkdir(BAK_DIR, { recursive: true })
  const stamp = new Date().toISOString().replace(/[:.]/g, '-')
  let suffix = 0
  while (true) {
    const tail = suffix === 0 ? '' : `-${suffix}`
    const candidate = path.join(BAK_DIR, `${name}.${stamp}${tail}.mjs`)
    try {
      await fs.access(candidate)
      suffix += 1
    } catch {
      return candidate
    }
  }
}

async function copyBackup(name, file) {
  const target = await nextBackupPath(name)
  await fs.copyFile(file, target)
  return target
}

async function moveBackup(name, file) {
  const target = await nextBackupPath(name)
  await fs.rename(file, target)
  return target
}

async function doReloadInternal() {
  const oldState = state
  const oldToolNames = new Set(oldState.tools.keys())
  let files
  try {
    await ensureDirs()
    files = await listPluginFiles()
  } catch (error) {
    return {
      ok: false,
      added: [],
      removed: [],
      errors: [`[reload] 扫描 plugins 失败：${formatError(error)}`],
    }
  }

  const newState = {
    plugins: new Map(),
    tools: new Map(),
    errors: engineError ? [`[engine] ${engineError}`] : [],
  }
  state = newState

  for (const entry of oldState.plugins.values()) {
    const error = await disposeEntry(entry)
    if (error) newState.errors.push(`[reload] 清理旧插件 ${entry.name} 失败：${error}`)
  }

  for (const file of files) {
    const baseName = path.basename(file, '.mjs')
    try {
      const result = await loadPluginFile(file, newState)
      if (result.errors.length > 0) newState.errors.push(...result.errors)
    } catch (error) {
      newState.errors.push(`[${baseName}.mjs] 未捕获错误：${formatError(error)}`)
    }
  }

  const added = [...newState.tools.keys()].filter((name) => !oldToolNames.has(name)).sort()
  const removed = [...oldToolNames].filter((name) => !newState.tools.has(name)).sort()
  return { ok: true, added, removed, errors: newState.errors }
}

function enqueueMutation(task) {
  const run = mutationTail.then(task, task)
  mutationTail = run.catch(() => {})
  return run
}

async function writePlugin(name, code) {
  const file = pluginPath(name)
  try {
    await ensureDirs()
    try {
      const stat = await fs.stat(file)
      if (!stat.isFile()) throw new Error('目标路径不是普通文件')
      await copyBackup(name, file)
    } catch (error) {
      if (error.code !== 'ENOENT') throw error
    }

    const tmp = path.join(PLUGIN_DIR, `.${name}.${process.pid}.${Date.now()}.tmp`)
    await fs.writeFile(tmp, code, 'utf8')
    try {
      await fs.rename(tmp, file)
    } catch (error) {
      await fs.rm(tmp, { force: true })
      throw error
    }
  } catch (error) {
    return { ok: false, tools: [], error: formatError(error) }
  }

  const reloadResult = await doReloadInternal()
  if (!reloadResult.ok) {
    return { ok: false, tools: [], error: reloadResult.errors.join('; ') }
  }

  const entry = state.plugins.get(name)
  const tools = entry ? [...entry.fullNames].sort() : []
  const pluginErrors = reloadResult.errors.filter((message) => message.startsWith(`[${name}.mjs]`))
  let error = null
  if (!entry) {
    error = pluginErrors.length > 0
      ? pluginErrors.join('; ')
      : (reloadResult.errors.length > 0 ? reloadResult.errors.join('; ') : '插件未加载')
  } else if (pluginErrors.length > 0) {
    error = pluginErrors.join('; ')
  }
  return { ok: Boolean(entry) && !error, tools, error }
}

async function deletePlugin(name) {
  const file = pluginPath(name)
  try {
    await ensureDirs()
    const stat = await fs.stat(file)
    if (!stat.isFile()) throw new Error('目标路径不是普通文件')
    await moveBackup(name, file)
  } catch (error) {
    if (error.code === 'ENOENT') {
      return { ok: false, statusCode: 404, error: '插件不存在' }
    }
    return { ok: false, statusCode: 500, error: formatError(error) }
  }

  const reloadResult = await doReloadInternal()
  return {
    ok: true,
    removed: reloadResult.removed,
    errors: reloadResult.errors,
  }
}

function readBody(req) {
  return new Promise((resolve, reject) => {
    const chunks = []
    let size = 0
    let settled = false

    const fail = (error) => {
      if (settled) return
      settled = true
      reject(error)
    }

    req.on('data', (chunk) => {
      if (settled) return
      size += chunk.length
      if (size > BODY_LIMIT) {
        fail(new RequestError('请求体超过 2 MiB', 413))
        return
      }
      chunks.push(chunk)
    })
    req.on('end', () => {
      if (settled) return
      settled = true
      resolve(Buffer.concat(chunks).toString('utf8'))
    })
    req.on('error', fail)
    req.on('aborted', () => fail(new RequestError('请求被中断')))
  })
}

async function readJsonBody(req) {
  const text = await readBody(req)
  if (!text.trim()) throw new RequestError('请求体不能为空')
  let value
  try {
    value = JSON.parse(text)
  } catch (error) {
    throw new RequestError(`JSON 解析失败：${formatError(error)}`)
  }
  if (!isObject(value)) throw new RequestError('请求体必须是 JSON 对象')
  return value
}

function sendJson(res, statusCode, payload) {
  if (res.writableEnded) return
  let body
  try {
    body = JSON.stringify(payload)
    if (body === undefined) throw new Error('payload 不能序列化')
  } catch (error) {
    statusCode = 500
    body = JSON.stringify({ ok: false, error: `响应序列化失败：${formatError(error)}` })
  }
  if (!res.headersSent) {
    res.statusCode = statusCode
    res.setHeader('Content-Type', 'application/json')
    res.setHeader('Content-Length', Buffer.byteLength(body))
  }
  res.end(body)
}

async function handleRequest(req, res) {
  const method = (req.method || 'GET').toUpperCase()
  const url = new URL(req.url || '/', `http://${HOST}:${PORT}`)
  const pathname = url.pathname

  if (method === 'GET' && pathname === '/health') {
    sendJson(res, 200, {
      ok: true,
      plugins: state.plugins.size,
      tools: state.tools.size,
      node: process.versions.node,
      errors: [...state.errors],
    })
    return
  }

  if (method === 'GET' && pathname === '/tools') {
    const tools = [...state.tools.values()].map((tool) => ({
      name: tool.name,
      description: tool.description,
      parameters: tool.parameters,
    }))
    sendJson(res, 200, tools)
    return
  }

  if (method === 'POST' && pathname === '/invoke') {
    try {
      const body = await readJsonBody(req)
      if (typeof body.name !== 'string' || body.name.length === 0) {
        sendJson(res, 400, { ok: false, error: 'name 必须是非空字符串' })
        return
      }
      const args = body.arguments === undefined ? {} : body.arguments
      if (!isObject(args)) {
        sendJson(res, 400, { ok: false, error: 'arguments 必须是对象' })
        return
      }
      const tool = state.tools.get(body.name)
      if (!tool) {
        sendJson(res, 200, { ok: false, error: `未知工具：${body.name}` })
        return
      }
      try {
        const result = await tool.fn(args)
        sendJson(res, 200, {
          ok: true,
          result: typeof result === 'string' ? result : String(result),
        })
      } catch (error) {
        sendJson(res, 200, { ok: false, error: formatError(error) })
      }
    } catch (error) {
      sendJson(res, error.statusCode || 400, { ok: false, error: formatError(error) })
    }
    return
  }

  if (method === 'POST' && pathname === '/write') {
    try {
      const body = await readJsonBody(req)
      if (!isValidPluginName(body.name)) {
        sendJson(res, 400, {
          ok: false,
          tools: [],
          error: 'name 只允许 [a-zA-Z0-9_-]，拒绝路径穿越',
        })
        return
      }
      if (typeof body.code !== 'string') {
        sendJson(res, 400, { ok: false, tools: [], error: 'code 必须是字符串' })
        return
      }
      const result = await enqueueMutation(() => writePlugin(body.name, body.code))
      sendJson(res, 200, result)
    } catch (error) {
      sendJson(res, error.statusCode || 400, {
        ok: false,
        tools: [],
        error: formatError(error),
      })
    }
    return
  }

  if (method === 'POST' && pathname === '/delete') {
    try {
      const body = await readJsonBody(req)
      if (!isValidPluginName(body.name)) {
        sendJson(res, 400, { ok: false, error: 'name 只允许 [a-zA-Z0-9_-]' })
        return
      }
      const result = await enqueueMutation(() => deletePlugin(body.name))
      const statusCode = result.statusCode || 200
      delete result.statusCode
      sendJson(res, statusCode, result)
    } catch (error) {
      sendJson(res, error.statusCode || 400, { ok: false, error: formatError(error) })
    }
    return
  }

  if (method === 'POST' && pathname === '/reload') {
    const result = await enqueueMutation(doReloadInternal)
    sendJson(res, result.ok ? 200 : 500, result)
    return
  }

  if (['/health', '/tools', '/invoke', '/write', '/delete', '/reload'].includes(pathname)) {
    sendJson(res, 405, { ok: false, error: '方法不允许' })
    return
  }
  sendJson(res, 404, { ok: false, error: '接口不存在' })
}

async function shutdown(signal) {
  if (shuttingDown) return
  shuttingDown = true
  logInfo(`收到 ${signal}，准备退出`)
  if (server) {
    await new Promise((resolve) => server.close(() => resolve()))
  }
  const oldState = state
  state = { plugins: new Map(), tools: new Map(), errors: [] }
  for (const entry of oldState.plugins.values()) {
    const error = await disposeEntry(entry)
    if (error) logWarn(`退出时清理插件 ${entry.name} 失败：${error}`)
  }
  logInfo('已停止')
  process.exit(0)
}

async function main() {
  engineError = await initEngine()
  if (engineError) {
    logWarn(engineError)
  } else {
    logInfo(`Cordis Context 已创建，引擎模式：${engineMode}`)
  }

  const reloadResult = await doReloadInternal()
  if (!reloadResult.ok) {
    logError(reloadResult.errors.join('; '))
  }
  for (const error of state.errors) logWarn(error)

  server = http.createServer((req, res) => {
    handleRequest(req, res).catch((error) => {
      sendJson(res, 500, { ok: false, error: formatError(error) })
    })
  })
  server.on('error', (error) => {
    logError(`HTTP 服务错误：${formatError(error)}`)
    process.exitCode = 1
  })
  server.listen(PORT, HOST, () => {
    logInfo(`监听 http://${HOST}:${PORT}`)
    logInfo(`已加载插件 ${state.plugins.size} 个：${[...state.plugins.keys()].join(', ') || '无'}`)
    logInfo(`已注册工具 ${state.tools.size} 个`)
  })
}

process.on('SIGINT', () => {
  shutdown('SIGINT').catch((error) => logError(formatError(error)))
})
process.on('SIGTERM', () => {
  shutdown('SIGTERM').catch((error) => logError(formatError(error)))
})
process.on('unhandledRejection', (error) => {
  logError(`未处理的 Promise 拒绝：${formatError(error)}`)
})

main().catch((error) => {
  logError(`启动失败：${formatError(error)}`)
  process.exitCode = 1
})