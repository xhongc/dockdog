import { test, expect, waitFor, agentToken, approvalToken } from './support/app.js'

const tokenOpts = { token: agentToken, cookie: false }

async function startRun(api, message, options = tokenOpts) {
  const response = await api.post('/api/agent/runs', { message }, options)
  expect(response.status).toBe(202)
  return response.data.run
}

async function waitRun(api, id, statuses = ['completed', 'failed'], options = tokenOpts) {
  return waitFor(async () => {
    const result = await api.get('/api/agent/runs/' + id, options)
    return result.status === 200 && statuses.includes(result.data.run.status) ? result.data.run : null
  }, { timeout: 15_000, message: 'Agent 运行未进入预期状态' })
}

test.describe('Agent 权限与工具', () => {
  test('Manifest 与令牌权限隔离', async ({ api }) => {
    expect((await api.get('/api/agent/manifest', { cookie: false })).status).toBe(401)
    const manifest = await api.get('/api/agent/manifest', tokenOpts)
    expect(manifest.status).toBe(200)
    expect(manifest.data.agentProtocol).toBe('dockdog.agent/v1')
    expect(manifest.data.auth).toMatchObject({ agentTokenCanApprove: false, approvalToken: true })
    expect(manifest.data.tools.some(tool => tool.name === 'system_status' && tool.risk === 'low')).toBe(true)
    expect(manifest.data.runtime.yolo).toBe(false)

    const approvalOpts = { token: approvalToken, cookie: false }
    expect((await api.get('/api/agent/manifest', approvalOpts)).status).toBe(200)
    expect((await api.get('/api/agent/tools', approvalOpts)).status).toBe(403)
    expect((await api.post('/api/agent/runs', { message: 'hi' }, approvalOpts)).status).toBe(403)
    expect((await api.post('/api/agent/tools/system_status/invoke', { arguments: {} }, approvalOpts)).status).toBe(403)
    expect((await api.post('/api/agent/runs/missing/approve', { decisions: { 'x': true } }, tokenOpts)).status).toBe(403)
    const expired = await api.post('/api/agent/runs/missing/approve', { decisions: { 'x': true } }, approvalOpts)
    expect(expired.status).toBe(409)
    expect(expired.data.expired).toBe(true)
  })

  test('低风险工具直接调用，高风险工具需要审批', async ({ app, api }) => {
    const status = await api.post('/api/agent/tools/system_status/invoke', { arguments: {} }, tokenOpts)
    expect(status.status).toBe(200)
    expect(status.data.ok).toBe(true)
    expect(status.data.result.containers.running).toBe(2)

    const denied = await api.post('/api/agent/tools/manage_container/invoke', { arguments: { container: 'worker', action: 'stop' }, approved: false }, tokenOpts)
    expect(denied.status).toBe(409)
    expect(denied.data.requiresApproval).toBe(true)
    expect(denied.data.preview).toMatchObject({ container: 'c-worker-002', action: 'stop' })
    expect(app.readState().containers.find(item => item.name === 'worker').state).toBe('running')

    const approved = await api.post('/api/agent/tools/manage_container/invoke', { arguments: { container: 'worker', action: 'stop' }, approved: true }, tokenOpts)
    expect(approved.status).toBe(200)
    expect(app.readState().containers.find(item => item.name === 'worker').state).toBe('exited')
  })
})

test.describe('Agent 对话运行与审批', () => {
  test('模型调用低风险工具并返回最终回复', async ({ app, api }) => {
    app.model.queue([
      { toolCalls: [{ id: 'call-list', name: 'list_containers', arguments: { status: 'running' } }] },
      { text: '当前有 web 和 worker 两个运行中容器。' },
    ])
    const run = await startRun(api, '列出运行中的容器')
    const finished = await waitRun(api, run.id)
    expect(finished.status).toBe('completed')
    expect(finished.reply).toContain('web 和 worker')
    expect(finished.steps.some(step => step.name === 'list_containers' && step.status === 'completed')).toBe(true)
    expect(app.model.requests.length).toBeGreaterThanOrEqual(2)
  })

  test('高风险工具暂停运行，Agent 令牌不能审批，浏览器会话可批准', async ({ app, api }) => {
    app.model.queue([
      { toolCalls: [{ id: 'call-stop', name: 'manage_container', arguments: { container: 'web', action: 'stop' } }] },
      { text: '已停止 web 容器。' },
    ])
    const run = await startRun(api, '停止 web 容器')
    const pending = await waitRun(api, run.id, ['awaiting_approval'])
    expect(pending.pending.length).toBe(1)
    const callId = pending.pending[0].id
    expect((await api.post('/api/agent/runs/' + run.id + '/approve', { decisions: { [callId]: true } }, tokenOpts)).status).toBe(403)
    const decided = await api.post('/api/agent/runs/' + run.id + '/approve', { decisions: { [callId]: true } })
    expect(decided.status).toBe(202)
    const finished = await waitRun(api, run.id)
    expect(finished.status).toBe('completed')
    expect(finished.steps.some(step => step.name === 'manage_container' && step.status === 'completed')).toBe(true)
    expect(app.readState().containers.find(item => item.name === 'web').state).toBe('exited')
  })

  test('拒绝审批不会执行高风险工具', async ({ app, api }) => {
    app.model.queue([
      { toolCalls: [{ id: 'call-remove', name: 'manage_container', arguments: { container: 'legacy', action: 'remove' } }] },
      { text: '已按你的决定取消删除。' },
    ])
    const run = await startRun(api, '删除 legacy 容器')
    const pending = await waitRun(api, run.id, ['awaiting_approval'])
    const callId = pending.pending[0].id
    expect((await api.post('/api/agent/runs/' + run.id + '/approve', { decisions: { [callId]: false } })).status).toBe(202)
    const finished = await waitRun(api, run.id)
    expect(finished.status).toBe('completed')
    expect(finished.steps.some(step => step.status === 'rejected')).toBe(true)
    expect(app.readState().containers.some(item => item.name === 'legacy')).toBe(true)
  })

  test('YOLO 模式自动预览并执行高风险操作', async ({ app, api }) => {
    const settings = await api.put('/api/ai/settings', { model: 'fake-model', baseUrl: app.model.url, yolo: true })
    expect(settings.status).toBe(200)
    expect((await api.get('/api/agent/manifest', tokenOpts)).data.runtime.yolo).toBe(true)
    const direct = await api.post('/api/agent/tools/manage_container/invoke', { arguments: { container: 'worker', action: 'restart' } }, tokenOpts)
    expect(direct.status).toBe(200)
    expect(app.readState().containers.find(item => item.name === 'worker').state).toBe('running')

    app.model.queue([
      { toolCalls: [{ id: 'call-yolo', name: 'manage_container', arguments: { container: 'worker', action: 'stop' } }] },
      { text: 'YOLO 已自动停止 worker。' },
    ])
    const run = await startRun(api, '停止 worker 容器')
    const finished = await waitRun(api, run.id, ['completed', 'awaiting_approval'])
    expect(finished.status).toBe('completed')
    expect(finished.steps.some(step => step.name === 'manage_container' && step.status === 'completed')).toBe(true)
    expect(app.readState().containers.find(item => item.name === 'worker').state).toBe('exited')
  })

  test('YOLO 下需要新密钥仍暂停审批且密钥不泄露给模型', async ({ app, api, page }) => {
    expect((await api.put('/api/ai/settings', { model: 'fake-model', baseUrl: app.model.url, yolo: true })).status).toBe(200)
    const yaml = 'services:\n  app:\n    image: nginx:1.27\n    ports:\n      - "18088:80"\n    environment:\n      DB_PASSWORD: ${DB_PASSWORD}\n'
    const environment = 'DB_PASSWORD=DOCKDOG_SECRET_DB_PASSWORD\n'
    app.model.queue([
      { toolCalls: [{ id: 'call-deploy', name: 'deploy_project', arguments: { name: 'secret-app', yaml, environment } }] },
      { text: '已部署 secret-app。' },
    ])
    const run = await startRun(api, '部署需要密码的 secret-app')
    const pending = await waitRun(api, run.id, ['awaiting_approval'])
    expect(pending.pending.length).toBe(1)
    expect(pending.pending[0].secrets).toContain('DOCKDOG_SECRET_DB_PASSWORD')
    const callId = pending.pending[0].id
    const secret = 'super-secret-value-for-e2e'
    expect((await api.post('/api/agent/runs/' + run.id + '/approve', { decisions: { [callId]: true }, secrets: { [callId]: { DOCKDOG_SECRET_DB_PASSWORD: secret } } })).status).toBe(202)
    const finished = await waitRun(api, run.id, ['completed', 'failed'])
    expect(finished.status).toBe('completed')
    expect((await api.get('/api/projects')).data.projects.some(project => project.name === 'secret-app')).toBe(true)
    expect(JSON.stringify(app.model.requests)).not.toContain(secret)
    expect(JSON.stringify(finished)).not.toContain(secret)
    expect(JSON.stringify(await api.get('/api/security/audit'))).not.toContain(secret)
  })
})
