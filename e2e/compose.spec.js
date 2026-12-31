import { test, expect, waitFor } from './support/app.js'

const yamlFor = port => `services:
  app:
    image: nginx:1.27
    ports:
      - "${port}:80"
    environment:
      APP_ENV: e2e
  helper:
    image: busybox:1.36
    command: sleep 3600
`

async function deploy(api, body) {
  const response = await api.post('/api/compose', body)
  if (response.status !== 202) return { response, job: null }
  const jobId = response.data.jobId
  const job = await waitFor(async () => {
    const result = await api.get('/api/jobs/' + jobId)
    if (result.status !== 200) throw new Error('job ' + result.status)
    return ['succeeded', 'failed'].includes(result.data.status) ? result.data : null
  }, { timeout: 20_000, message: '部署任务未结束' })
  return { response, job }
}

test.describe('Compose 项目', () => {
  test('预检拒绝无效与高风险配置，导入后可导出和删除', async ({ api }) => {
    const bad = await api.post('/api/compose/preflight', { name: 'badproj', yaml: 'services:\n  app:\n    image: [unterminated' })
    expect(bad.status).toBe(400)
    const risky = await api.post('/api/compose/preflight', { name: 'riskproj', yaml: 'services:\n  app:\n    image: nginx:1.27\n    privileged: true\n    network_mode: host\n' })
    expect(risky.status).toBe(200)
    expect(risky.data.safetyIssues.length).toBeGreaterThan(0)

    const imported = await api.post('/api/projects/import', { name: 'imported-app', yaml: yamlFor(18090) })
    expect(imported.status).toBe(201)
    expect(imported.data.importedOnly).toBe(true)
    const config = await api.get('/api/projects/imported-app/config')
    expect(config.status).toBe(200)
    expect(config.data.yaml).toContain('nginx:1.27')
    const exported = await api.get('/api/projects/imported-app/export')
    expect(exported.status).toBe(200)
    expect(exported.data.name).toBe('imported-app')
    expect((await api.del('/api/projects/imported-app')).status).toBe(200)
  })

  test('部署、查看、启停、替换、回滚、卸载', async ({ api }) => {
    const conflict = await api.post('/api/compose', { name: 'conflict-app', yaml: 'services:\n  app:\n    image: nginx:1.27\n    ports:\n      - "8080:80"\n' })
    expect(conflict.status).toBe(409)

    const first = await deploy(api, { name: 'e2e-app', yaml: yamlFor(18080) })
    expect(first.response.status).toBe(202)
    expect(first.job.status, JSON.stringify(first.job)).toBe('succeeded')
    expect(first.job.logs).toContain('Container e2e-app-app-1 Started')
    let projects = (await api.get('/api/projects')).data.projects
    expect(projects.some(project => project.name === 'e2e-app')).toBe(true)
    expect((await api.get('/api/containers')).data.containers.some(item => item.project === 'e2e-app' && item.name === 'e2e-app-app-1')).toBe(true)

    expect((await api.post('/api/projects/e2e-app/action', { action: 'restart' })).status).toBe(200)
    expect((await api.post('/api/projects/e2e-app/action', { action: 'stop' })).status).toBe(200)
    expect((await api.post('/api/projects/e2e-app/action', { action: 'start' })).status).toBe(200)
    expect((await api.post('/api/projects/e2e-app/action', { action: 'bogus' })).status).toBe(400)
    expect((await api.put('/api/projects/e2e-app/auto-update', { autoUpdate: true })).data.autoUpdate).toBe(true)
    expect((await api.get('/api/projects')).data.projects.find(project => project.name === 'e2e-app').autoUpdate).toBe(true)

    const noReplace = await api.post('/api/compose', { name: 'e2e-app', yaml: yamlFor(18081) })
    expect(noReplace.status).toBe(409)
    const replace = await deploy(api, { name: 'e2e-app', yaml: yamlFor(18081), replace: true, confirm: true })
    expect(replace.job.status).toBe('succeeded')
    expect((await api.get('/api/projects/e2e-app/config')).data.yaml).toContain('18081:80')

    const rollback = await api.post('/api/projects/e2e-app/action', { action: 'rollback' })
    expect(rollback.status).toBe(200)
    expect((await api.get('/api/projects/e2e-app/config')).data.yaml).toContain('18080:80')

    const removed = await api.post('/api/agent/tools/remove_project/invoke', { arguments: { name: 'e2e-app', removeVolumes: false }, approved: true })
    expect(removed.status).toBe(200)
    expect((await api.get('/api/projects')).data.projects.some(project => project.name === 'e2e-app')).toBe(false)
    expect((await api.get('/api/containers')).data.containers.some(item => item.project === 'e2e-app')).toBe(false)
  })

  test('部署失败返回错误并恢复现场', async ({ app, api }) => {
    app.patchState(state => { state.failCompose = { failproj: 'exploded for test' } })
    const failed = await deploy(api, { name: 'failproj', yaml: yamlFor(18082) })
    expect(failed.job.status).toBe('failed')
    expect((failed.job.error || '') + (failed.job.logs || '')).toContain('exploded for test')
    expect((await api.get('/api/projects')).data.projects.some(project => project.name === 'failproj')).toBe(false)
  })
})
