import fs from 'node:fs'
import path from 'node:path'
import { test, expect, waitFor } from './support/app.js'

async function runTask(api, id) {
  const started = await api.post('/api/automation/tasks/' + id + '/run')
  expect(started.status).toBe(202)
  return waitFor(async () => {
    const result = await api.get('/api/jobs/' + started.data.id)
    return result.status === 200 && ['succeeded', 'failed'].includes(result.data.status) ? result.data : null
  }, { timeout: 20_000, message: '自动化任务未结束' })
}

test.describe('自动化与备份', () => {
  test('任务 CRUD、校验、启停与容器重启', async ({ app, api }) => {
    expect((await api.post('/api/automation/tasks', { name: '坏任务', type: 'bogus', intervalMinutes: 10, targets: ['web'] })).status).toBe(400)
    expect((await api.post('/api/automation/tasks', { name: '不存在目标', type: 'container-restart', enabled: true, intervalMinutes: 60, targets: ['ghost'] })).status).toBe(400)
    const created = await api.post('/api/automation/tasks', { name: '重启 worker', type: 'container-restart', enabled: true, intervalMinutes: 60, targets: ['c-worker-002'], delayMinutes: 0 })
    expect(created.status).toBe(200)
    expect(created.data.id).toBeTruthy()
    const task = created.data
    expect((await api.get('/api/automation')).data.tasks.some(item => item.id === task.id)).toBe(true)

    const updated = await api.put('/api/automation/tasks/' + task.id, { ...task, name: '重启 worker（已更新）', enabled: false })
    expect(updated.status).toBe(200)
    expect(updated.data).toMatchObject({ name: '重启 worker（已更新）', enabled: false })
    const enabled = await api.put('/api/automation/tasks/' + task.id, { ...updated.data, enabled: true })
    expect(enabled.data.enabled).toBe(true)

    const job = await runTask(api, task.id)
    expect(job.status).toBe('succeeded')
    expect(app.readState().calls.some(call => call.args[0] === 'restart' && call.args.includes('c-worker-002'))).toBe(true)
    const after = (await api.get('/api/automation')).data.tasks.find(item => item.id === task.id)
    expect(after.lastRun).toBeTruthy()
    expect((await api.del('/api/automation/tasks/' + task.id)).status).toBe(200)
    expect((await api.get('/api/automation')).data.tasks.some(item => item.id === task.id)).toBe(false)
  })

  test('数据卷备份、下载与恢复', async ({ app, api }) => {
    const created = await api.post('/api/automation/tasks', { name: '备份 demo_data', type: 'volume-backup', enabled: true, intervalMinutes: 360, targets: ['demo_data'], delayMinutes: 0, retentionCount: 2 })
    expect(created.status).toBe(200)
    const job = await runTask(api, created.data.id)
    expect(job.status, JSON.stringify(job)).toBe('succeeded')
    const backups = (await api.get('/api/backups')).data.backups
    const backup = backups.find(item => item.kind === 'volume' && item.volume === 'demo_data')
    expect(backup).toBeTruthy()
    expect(backup.size).toBeGreaterThan(0)
    expect(backup.sha256).toMatch(/^[0-9a-f]{64}$/)

    const download = await api.get('/api/backups/' + backup.id + '/download', { raw: true })
    expect(download.status).toBe(200)
    expect(download.buffer[0]).toBe(0x1f)
    expect(download.buffer[1]).toBe(0x8b)

    const restored = await api.post('/api/backups/' + backup.id + '/restore', { target: 'extra_data' })
    expect(restored.status).toBe(200)
    const data = app.readState().volumeData.extra_data
    expect(data['index.html']).toContain('Hello Dockdog')
    expect(data['notes.txt']).toBe('extra volume')

    expect((await api.post('/api/backups/' + backup.id + '/restore', { target: '../bad' })).status).not.toBe(200)
    expect((await api.get('/api/backups/missing/download')).status).toBe(404)
  })

  test('目录备份与恢复到空目录', async ({ app, api }) => {
    const source = path.join(app.dataDir, 'source-dir')
    const target = path.join(app.dataDir, 'restore-dir')
    fs.mkdirSync(path.join(source, 'nested'), { recursive: true })
    fs.mkdirSync(target)
    fs.writeFileSync(path.join(source, 'hello.txt'), 'hello backup')
    fs.writeFileSync(path.join(source, 'nested', 'data.txt'), 'nested data')

    const created = await api.post('/api/automation/tasks', { name: '目录备份', type: 'directory-backup', enabled: true, intervalMinutes: 360, targets: [source], delayMinutes: 0, retentionCount: 3 })
    expect(created.status).toBe(200)
    const job = await runTask(api, created.data.id)
    expect(job.status).toBe('succeeded')
    const backup = (await api.get('/api/backups')).data.backups.find(item => item.kind === 'directory' && item.volume === source)
    expect(backup).toBeTruthy()
    expect((await api.post('/api/backups/' + backup.id + '/restore', { target })).status).toBe(200)
    expect(fs.readFileSync(path.join(target, 'hello.txt'), 'utf8')).toBe('hello backup')
    expect(fs.readFileSync(path.join(target, 'nested', 'data.txt'), 'utf8')).toBe('nested data')
  })

  test('镜像更新任务检查并重新部署项目', async ({ app, api }) => {
    const yaml = 'services:\n  app:\n    image: nginx:1.27\n    ports:\n      - "18085:80"\n'
    const deploy = await api.post('/api/compose', { name: 'update-app', yaml })
    expect(deploy.status).toBe(202)
    await waitFor(async () => (await api.get('/api/jobs/' + deploy.data.jobId)).data.status === 'succeeded', { message: '项目部署失败' })
    const created = await api.post('/api/automation/tasks', { name: '自动更新', type: 'image-update', enabled: true, intervalMinutes: 360, targets: ['update-app'], delayMinutes: 0 })
    expect(created.status).toBe(200)
    const job = await runTask(api, created.data.id)
    expect(job.status, JSON.stringify(job)).toBe('succeeded')
    const state = app.readState()
    expect(state.images.find(image => image.repository === 'nginx' && image.tag === '1.27').id).toBe('sha256:nginx-new')
    expect(state.calls.some(call => call.args[0] === 'compose' && call.args.includes('up'))).toBe(true)
  })
})
