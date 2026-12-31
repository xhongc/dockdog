import { test, expect } from './support/app.js'

test.describe('设置与安全', () => {
  test('AI 设置保存、校验、YOLO 与审计', async ({ api }) => {
    const initial = await api.get('/api/ai/settings')
    expect(initial.status).toBe(200)
    expect(initial.data).toMatchObject({ model: 'fake-model', yolo: false })
    expect((await api.put('/api/ai/settings', { model: 'bad model', baseUrl: 'https://example.com/v1', yolo: true })).status).toBe(400)
    expect((await api.put('/api/ai/settings', { model: 'fake-model', baseUrl: 'ftp://example.com', yolo: true })).status).toBe(400)
    const saved = await api.put('/api/ai/settings', { model: 'fake-model-2', baseUrl: 'https://example.com/v1', yolo: true })
    expect(saved.status).toBe(200)
    expect(saved.data).toMatchObject({ model: 'fake-model-2', baseUrl: 'https://example.com/v1', yolo: true })
    expect((await api.get('/api/ai/settings')).data.yolo).toBe(true)
    expect((await api.get('/api/agent/manifest')).data.runtime.yolo).toBe(true)
    const audit = (await api.get('/api/security/audit')).data.events
    expect(audit.some(event => event.action === 'ai.settings_updated')).toBe(true)
  })

  test('密码修改、旧密码失效、会话撤销', async ({ app, api }) => {
    const second = await fetch(app.baseURL + '/api/login', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ password: app.password }) })
    expect(second.status).toBe(200)
    const cookie = second.headers.getSetCookie().find(value => value.startsWith('dockdog_session=')).split(';')[0]
    expect((await fetch(app.baseURL + '/api/session', { headers: { Cookie: cookie } }).then(r => r.json())).authenticated).toBe(true)

    const sessions = (await api.get('/api/security/sessions')).data.sessions
    expect(sessions.length).toBeGreaterThanOrEqual(2)
    const revoked = await api.post('/api/security/sessions/revoke-others')
    expect(revoked.status).toBe(200)
    expect(revoked.data.revoked).toBeGreaterThanOrEqual(1)
    expect((await fetch(app.baseURL + '/api/session', { headers: { Cookie: cookie } }).then(r => r.json())).authenticated).toBe(false)

    expect((await api.put('/api/security/password', { current: 'wrong-password', new: 'new-password-12345' })).status).toBe(401)
    expect((await api.put('/api/security/password', { current: app.password, new: 'short' })).status).toBe(400)
    const changed = await api.put('/api/security/password', { current: app.password, new: 'new-password-12345' })
    expect(changed.status).toBe(200)
    expect((await api.get('/api/session')).data.authenticated).toBe(true)
    const oldLogin = await fetch(app.baseURL + '/api/login', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ password: app.password }) })
    expect(oldLogin.status).toBe(401)
    const newLogin = await fetch(app.baseURL + '/api/login', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ password: 'new-password-12345' }) })
    expect(newLogin.status).toBe(200)
    const events = (await api.get('/api/security/audit')).data.events.map(event => event.action)
    expect(events).toEqual(expect.arrayContaining(['auth.login', 'security.password_changed', 'security.sessions_revoked']))
  })

  test('通知设置与资源监控设置、采样、历史', async ({ api }) => {
    expect((await api.get('/api/notifications')).data.configured).toBe(false)
    expect((await api.put('/api/notifications', { webhookUrl: 'not-a-url', success: true, failure: true })).status).toBe(400)
    const saved = await api.put('/api/notifications', { webhookUrl: 'https://example.com/hook', success: true, failure: true, clear: false })
    expect(saved.status).toBe(200)
    expect(saved.data).toMatchObject({ configured: true, success: true, failure: true })
    const kept = await api.put('/api/notifications', { webhookUrl: '', success: false, failure: true, clear: false })
    expect(kept.data).toMatchObject({ configured: true, success: false, failure: true })
    const cleared = await api.put('/api/notifications', { webhookUrl: '', success: false, failure: true, clear: true })
    expect(cleared.data.configured).toBe(false)

    expect((await api.get('/api/monitoring/settings')).status).toBe(200)
    expect((await api.put('/api/monitoring/settings', { cpuPercent: 101, memoryPercent: 50 })).status).toBe(400)
    const thresholds = await api.put('/api/monitoring/settings', { cpuPercent: 75, memoryPercent: 80 })
    expect(thresholds.data).toMatchObject({ cpuPercent: 75, memoryPercent: 80 })
    expect((await api.post('/api/monitoring/sample')).status).toBe(200)
    const history = await api.get('/api/monitoring/history?hours=24')
    expect(history.status).toBe(200)
    expect(history.data.history.web.length).toBeGreaterThanOrEqual(1)
    expect(history.data.history.web[0]).toHaveProperty('cpuPercent')
  })
})
