import fs from 'node:fs'
import http from 'node:http'
import net from 'node:net'
import os from 'node:os'
import path from 'node:path'
import { spawn } from 'node:child_process'
import { fileURLToPath } from 'node:url'
import { test as base, expect } from '@playwright/test'

export const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..', '..')
export const binaryPath = path.join(root, 'e2e', '.tmp', 'dockdog')
export const fakeDockerPath = path.join(root, 'e2e', 'support', 'fake-docker.mjs')
export const defaultPassword = 'e2e-password-123'
export const agentToken = 'agent-token-e2e'
export const approvalToken = 'approval-token-e2e'

export function defaultDockerState() {
  return {
    containers: [
      {
        id: 'c-web-001', name: 'web', image: 'nginx:1.27', state: 'running', status: 'Up 2 minutes (healthy)', health: 'healthy',
        ports: '0.0.0.0:8080->80/tcp', project: 'demo', logs: 'web ready\nrequest GET /\n',
        env: ['APP_ENV=production', 'DB_PASSWORD=topsecret'], labels: { 'com.docker.compose.project': 'demo' },
        mounts: [{ Type: 'volume', Source: 'demo_data', Destination: '/usr/share/nginx/html', RW: true }],
        networks: { bridge: { IPAddress: '172.17.0.2' } }, restartPolicy: 'unless-stopped', restartCount: 0,
        cpu: '2.50%', memUsage: '64MiB / 1GiB', memPerc: '6.25%',
      },
      {
        id: 'c-worker-002', name: 'worker', image: 'busybox:1.36', state: 'running', status: 'Up 5 minutes',
        ports: '', project: 'demo', logs: 'worker tick\n', env: ['TZ=Asia/Shanghai'], labels: { 'com.docker.compose.project': 'demo' },
        mounts: [], networks: { demo_net: { IPAddress: '172.19.0.3' } }, restartPolicy: 'no', restartCount: 0,
        cpu: '0.10%', memUsage: '8MiB / 1GiB', memPerc: '0.78%',
      },
      {
        id: 'c-legacy-003', name: 'legacy', image: 'redis:7', state: 'exited', status: 'Exited (0) 1 hour ago',
        ports: '', project: '', logs: 'redis stopped\n', env: [], labels: {}, mounts: [{ Type: 'volume', Source: 'cache_data', Destination: '/data', RW: true }],
        networks: { bridge: { IPAddress: '172.17.0.3' } }, restartPolicy: 'no', restartCount: 1,
        cpu: '0.00%', memUsage: '0B / 1GiB', memPerc: '0.00%',
      },
    ],
    images: [
      { id: 'sha256:nginx-old', repository: 'nginx', tag: '1.27', size: '142MB', createdAt: '2 weeks ago', os: 'linux', architecture: 'amd64', digest: 'sha256:nginx-old-remote', repoDigests: ['nginx@sha256:nginx-old-remote'] },
      { id: 'sha256:busybox', repository: 'busybox', tag: '1.36', size: '4MB', createdAt: '3 weeks ago', os: 'linux', architecture: 'amd64', digest: 'sha256:busybox-remote', repoDigests: ['busybox@sha256:busybox-remote'] },
      { id: 'sha256:redis', repository: 'redis', tag: '7', size: '110MB', createdAt: '1 month ago', os: 'linux', architecture: 'amd64', digest: 'sha256:redis-remote', repoDigests: ['redis@sha256:redis-remote'] },
      { id: 'sha256:alpine', repository: 'alpine', tag: '3.20', size: '7MB', createdAt: '1 week ago', os: 'linux', architecture: 'amd64', digest: 'sha256:alpine-remote', repoDigests: ['alpine@sha256:alpine-remote'] },
      { id: 'sha256:dangling', repository: '<none>', tag: '<none>', size: '12MB', createdAt: '2 months ago', os: 'linux', architecture: 'amd64' },
    ],
    manifests: {
      'nginx:1.27': { digest: 'sha256:nginx-new-remote', configDigest: 'sha256:nginx-new' },
      'busybox:1.36': { digest: 'sha256:busybox-remote', configDigest: 'sha256:busybox' },
      'redis:7': { digest: 'sha256:redis-remote', configDigest: 'sha256:redis' },
      'alpine:3.20': { digest: 'sha256:alpine-remote', configDigest: 'sha256:alpine' },
    },
    volumes: [
      { name: 'demo_data', driver: 'local', mountpoint: '/var/lib/docker/volumes/demo_data/_data', scope: 'local' },
      { name: 'cache_data', driver: 'local', mountpoint: '/var/lib/docker/volumes/cache_data/_data', scope: 'local' },
      { name: 'extra_data', driver: 'local', mountpoint: '/var/lib/docker/volumes/extra_data/_data', scope: 'local' },
    ],
    volumeData: {
      demo_data: { 'index.html': '<h1>Hello Dockdog</h1>' },
      cache_data: { 'cache.bin': 'cached-data' },
      extra_data: { 'notes.txt': 'extra volume' },
    },
    networks: [
      { id: 'net-bridge', name: 'bridge', driver: 'bridge', scope: 'local', subnet: '172.17.0.0/16' },
      { id: 'net-demo', name: 'demo_net', driver: 'bridge', scope: 'local', subnet: '172.19.0.0/16' },
      { id: 'net-extra', name: 'extra_net', driver: 'bridge', scope: 'local', subnet: '172.20.0.0/16' },
    ],
    compose: {},
    calls: [],
  }
}

function freePort() {
  return new Promise((resolve, reject) => {
    const server = net.createServer()
    server.unref()
    server.on('error', reject)
    server.listen(0, '127.0.0.1', () => {
      const { port } = server.address()
      server.close(() => resolve(port))
    })
  })
}

function sleep(ms) { return new Promise(resolve => setTimeout(resolve, ms)) }

export async function waitFor(fn, { timeout = 20_000, interval = 100, message = 'condition not met' } = {}) {
  const deadline = Date.now() + timeout
  let lastError
  while (Date.now() < deadline) {
    try {
      const value = await fn()
      if (value) return value
    } catch (error) { lastError = error }
    await sleep(interval)
  }
  throw new Error(lastError ? `${message}: ${lastError.message}` : message)
}

async function startFakeModel() {
  const requests = []
  let handler = body => {
    const messages = body.messages || []
    const last = messages[messages.length - 1]
    if (last?.role === 'tool') return { text: '工具调用已完成。' }
    return { text: '你好，我是测试模型。' }
  }
  const server = http.createServer(async (req, res) => {
    try {
      const chunks = []
      for await (const chunk of req) chunks.push(chunk)
      const raw = Buffer.concat(chunks).toString('utf8')
      const body = raw ? JSON.parse(raw) : {}
      requests.push({ url: req.url, headers: req.headers, body })
      const reply = (await handler(body, requests)) || { text: '' }
      if (reply.status && reply.status >= 400) {
        res.writeHead(reply.status, { 'Content-Type': 'application/json' })
        res.end(JSON.stringify({ error: { message: reply.error || 'fake model error' } }))
        return
      }
      const toolCalls = reply.toolCalls || []
      const text = reply.text ?? ''
      if (body.stream) {
        res.writeHead(200, { 'Content-Type': 'text/event-stream', 'Cache-Control': 'no-cache', Connection: 'keep-alive' })
        if (toolCalls.length) {
          const deltaCalls = toolCalls.map((call, index) => ({
            index, id: call.id || `call_${requests.length}_${index}`, type: 'function',
            function: { name: call.name, arguments: typeof call.arguments === 'string' ? call.arguments : JSON.stringify(call.arguments || {}) },
          }))
          res.write('data: ' + JSON.stringify({ choices: [{ delta: { role: 'assistant', content: null, tool_calls: deltaCalls }, finish_reason: null }] }) + '\n\n')
          res.write('data: ' + JSON.stringify({ choices: [{ delta: {}, finish_reason: 'tool_calls' }] }) + '\n\n')
        } else {
          if (text) res.write('data: ' + JSON.stringify({ choices: [{ delta: { role: 'assistant', content: text }, finish_reason: null }] }) + '\n\n')
          res.write('data: ' + JSON.stringify({ choices: [{ delta: {}, finish_reason: 'stop' }] }) + '\n\n')
        }
        res.write('data: [DONE]\n\n')
        res.end()
      } else {
        res.writeHead(200, { 'Content-Type': 'application/json' })
        res.end(JSON.stringify({
          choices: [{
            message: {
              role: 'assistant', content: toolCalls.length ? null : text,
              ...(toolCalls.length ? { tool_calls: toolCalls.map((call, index) => ({ id: call.id || `call_${requests.length}_${index}`, type: 'function', function: { name: call.name, arguments: typeof call.arguments === 'string' ? call.arguments : JSON.stringify(call.arguments || {}) } })) } : {}),
            },
            finish_reason: toolCalls.length ? 'tool_calls' : 'stop',
          }],
        }))
      }
    } catch (error) {
      res.writeHead(500, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify({ error: { message: error.message } }))
    }
  })
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  const { port } = server.address()
  return {
    url: `http://127.0.0.1:${port}/v1`,
    requests,
    setHandler(fn) { handler = fn },
    queue(replies) {
      const pending = [...replies]
      handler = (body, all) => pending.length ? pending.shift() : { text: '完成。' }
    },
    close: () => new Promise(resolve => server.close(resolve)),
  }
}

function createClient(baseURL) {
  let cookie = ''
  async function request(method, urlPath, body, options = {}) {
    const headers = { ...(options.headers || {}) }
    if (body !== undefined && !(body instanceof Uint8Array)) headers['Content-Type'] = 'application/json'
    if (options.token) headers.Authorization = `Bearer ${options.token}`
    else if (cookie && options.cookie !== false) headers.Cookie = cookie
    const response = await fetch(baseURL + urlPath, {
      method, headers, redirect: 'manual',
      body: body === undefined ? undefined : (body instanceof Uint8Array ? body : JSON.stringify(body)),
    })
    const setCookies = typeof response.headers.getSetCookie === 'function' ? response.headers.getSetCookie() : []
    if (!options.noCookieUpdate) {
      const sessionCookie = setCookies.find(value => value.startsWith('dockdog_session='))
      if (sessionCookie) {
        const pair = sessionCookie.split(';')[0]
        cookie = pair === 'dockdog_session=' ? '' : pair
      }
    }
    const buffer = Buffer.from(await response.arrayBuffer())
    const text = options.raw ? '' : buffer.toString('utf8')
    let data = text
    if (!options.raw && text) { try { data = JSON.parse(text) } catch {} }
    return { status: response.status, data, text, buffer, headers: response.headers, setCookies }
  }
  return {
    request,
    get: (urlPath, options) => request('GET', urlPath, undefined, options),
    post: (urlPath, body, options) => request('POST', urlPath, body === undefined ? {} : body, options),
    put: (urlPath, body, options) => request('PUT', urlPath, body, options),
    patch: (urlPath, body, options) => request('PATCH', urlPath, body, options),
    del: (urlPath, body, options) => request('DELETE', urlPath, body, options),
    async login(password = defaultPassword) {
      cookie = ''
      const result = await request('POST', '/api/login', { password })
      return result
    },
    setCookie(value) { cookie = value },
    get cookie() { return cookie },
  }
}

export const test = base.extend({
  app: async ({}, use) => {
    const dataDir = fs.mkdtempSync(path.join(os.tmpdir(), 'dockdog-e2e-'))
    const binDir = path.join(dataDir, 'bin')
    fs.mkdirSync(binDir)
    fs.symlinkSync(fakeDockerPath, path.join(binDir, 'docker'))
    const statePath = path.join(dataDir, 'docker-state.json')
    const state = defaultDockerState()
    fs.writeFileSync(statePath, JSON.stringify(state, null, 2))
    const model = await startFakeModel()
    const port = await freePort()
    const baseURL = `http://127.0.0.1:${port}`
    const password = defaultPassword
    const env = {
      ...process.env,
      PORT: String(port),
      DOCKDOG_DATA_DIR: dataDir,
      DOCKDOG_PASSWORD: password,
      DOCKDOG_STORAGE_PATH: dataDir,
      DOCKDOG_AI_MODEL: 'fake-model',
      DOCKDOG_AI_BASE_URL: model.url,
      DOCKDOG_AI_API_KEY: 'fake-api-key',
      DOCKDOG_AGENT_TOKEN: agentToken,
      DOCKDOG_AGENT_APPROVAL_TOKEN: approvalToken,
      DOCKDOG_AGENT_DEPLOY_WAIT_SECONDS: '10',
      DOCKDOG_AGENT_YOLO: '',
      DOCKDOG_FAKE_DOCKER_STATE: statePath,
      PATH: `${binDir}:${process.env.PATH || ''}`,
    }
    const child = spawn(binaryPath, [], { cwd: root, env, stdio: ['ignore', 'pipe', 'pipe'] })
    let logs = ''
    child.stdout.on('data', chunk => { logs += chunk.toString() })
    child.stderr.on('data', chunk => { logs += chunk.toString() })
    let exited = false
    child.on('exit', () => { exited = true })
    try {
      await waitFor(async () => {
        if (exited) throw new Error(`server exited before ready\n${logs}`)
        const response = await fetch(baseURL + '/api/session')
        return response.ok
      }, { timeout: 20_000, interval: 100, message: 'server did not start' })
    } catch (error) {
      child.kill('SIGKILL')
      await model.close()
      fs.rmSync(dataDir, { recursive: true, force: true })
      throw new Error(`${error.message}\n${logs}`)
    }
    const client = createClient(baseURL)
    const readState = () => JSON.parse(fs.readFileSync(statePath, 'utf8'))
    const writeState = next => {
      if (Array.isArray(next)) { const current = readState(); current.containers = next; fs.writeFileSync(statePath, JSON.stringify(current, null, 2)); return }
      fs.writeFileSync(statePath, JSON.stringify(next, null, 2))
    }
    const patchState = fn => { const current = readState(); fn(current); fs.writeFileSync(statePath, JSON.stringify(current, null, 2)); return current }
    const app = {
      baseURL, dataDir, binDir, statePath, password, model, client,
      readState, writeState, patchState,
      logs: () => logs,
    }
    await use(app)
    exited = true
    child.kill('SIGTERM')
    await Promise.race([
      new Promise(resolve => child.once('exit', resolve)),
      sleep(2000).then(() => { try { child.kill('SIGKILL') } catch {} }),
    ])
    await model.close()
    fs.rmSync(dataDir, { recursive: true, force: true })
  },
  api: async ({ app }, use) => {
    const result = await app.client.login()
    if (result.status !== 200) throw new Error('login failed: ' + JSON.stringify(result.data))
    await use(app.client)
  },
})

export { expect }
