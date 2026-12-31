import { test, expect, waitFor, defaultPassword } from './support/app.js'

test.describe('认证与会话', () => {
  test('登录失败、登录成功、会话与退出', async ({ app }) => {
    const wrong = await app.client.login('wrong-password')
    expect(wrong.status).toBe(401)
    expect((await app.client.get('/api/session')).data.authenticated).toBe(false)
    expect((await app.client.get('/api/containers')).status).toBe(401)
    const ok = await app.client.login(defaultPassword)
    expect(ok.status).toBe(200)
    expect((await app.client.get('/api/session')).data.authenticated).toBe(true)
    expect((await app.client.post('/api/logout')).status).toBe(200)
    expect((await app.client.get('/api/session')).data.authenticated).toBe(false)
    expect((await app.client.get('/api/containers')).status).toBe(401)
  })
})

test.describe('容器与基础接口', () => {
  test('容器列表、详情、日志、统计、启停和删除', async ({ api }) => {
    const list = await api.get('/api/containers')
    expect(list.status).toBe(200)
    const names = list.data.containers.map(item => item.name)
    expect(names).toEqual(expect.arrayContaining(['web', 'worker', 'legacy']))
    const web = list.data.containers.find(item => item.name === 'web')
    expect(web.state).toBe('running')
    expect(web.health).toBe('healthy')

    const details = await api.get('/api/containers/c-web-001/details')
    expect(details.status).toBe(200)
    expect(JSON.stringify(details.data)).toContain('DB_PASSWORD')
    expect(JSON.stringify(details.data)).not.toContain('topsecret')

    const logs = await api.get('/api/containers/c-web-001/logs')
    expect(logs.status).toBe(200)
    expect(logs.data.logs).toContain('web ready')

    const stats = await api.get('/api/stats')
    expect(stats.status).toBe(200)
    expect(stats.data.stats.web.cpu).toContain('%')
    expect((await api.get('/api/summary')).data).toMatchObject({ total: 3, running: 2 })
    expect((await api.get('/api/system')).status).toBe(200)
    expect((await api.get('/api/templates/local')).status).toBe(200)

    expect((await api.post('/api/containers/c-web-001/stop')).status).toBe(200)
    expect((await api.get('/api/containers')).data.containers.find(item => item.name === 'web').state).toBe('exited')
    expect((await api.post('/api/containers/c-web-001/start')).status).toBe(200)
    expect((await api.get('/api/containers')).data.containers.find(item => item.name === 'web').state).toBe('running')
    expect((await api.post('/api/containers/c-web-001/restart')).status).toBe(200)
    expect((await api.del('/api/containers/c-legacy-003')).status).toBe(200)
    expect((await api.get('/api/containers')).data.containers.map(item => item.name)).not.toContain('legacy')
  })

  test('镜像检查、拉取、详情、批量删除与清理悬空镜像', async ({ api }) => {
    expect((await api.get('/api/images')).data.images.length).toBe(5)
    const check = await api.get('/api/images/check?image=nginx:1.27')
    expect(check.status).toBe(200)
    expect(check.data.updateAvailable).toBe(true)
    const details = await api.get('/api/images/sha256:redis/details')
    expect(details.status).toBe(200)
    expect(details.data.id).toBe('sha256:redis')

    const pull = await api.post('/api/images/pull', { image: 'alpine:3.19' })
    expect(pull.status).toBe(202)
    await waitFor(async () => (await api.get('/api/jobs/' + pull.data.jobId)).data.status === 'succeeded', { message: '镜像拉取未完成' })
    const images = (await api.get('/api/images')).data.images
    expect(images.some(image => image.repository === 'alpine' && image.tag === '3.19')).toBe(true)

    const prune = await api.post('/api/images/prune')
    expect(prune.status).toBe(200)
    expect((await api.get('/api/images')).data.images.some(image => image.repository === '<none>')).toBe(false)

    const bulk = await api.post('/api/images/bulk-delete', { ids: ['sha256:alpine'] })
    expect(bulk.status).toBe(200)
    expect(bulk.data.deleted).toBe(1)
    const inUse = await api.del('/api/images/sha256:nginx-old')
    expect(inUse.status).toBe(409)
  })

  test('数据卷与网络的创建、详情、冲突和删除', async ({ api }) => {
    const volumes = await api.get('/api/volumes')
    expect(volumes.data.volumes.map(item => item.name)).toEqual(expect.arrayContaining(['demo_data', 'cache_data', 'extra_data']))
    expect((await api.post('/api/volumes', { name: 'fresh_data' })).status).toBe(201)
    expect((await api.get('/api/volumes/fresh_data/details')).data.name).toBe('fresh_data')
    expect((await api.del('/api/volumes/demo_data')).status).toBe(409)
    expect((await api.del('/api/volumes/fresh_data')).status).toBe(200)
    expect((await api.post('/api/volumes', { name: '../bad' })).status).toBe(400)

    const networks = await api.get('/api/networks')
    expect(networks.data.networks.map(item => item.name)).toContain('demo_net')
    expect((await api.post('/api/networks', { name: 'e2e_net', driver: 'bridge' })).status).toBe(201)
    const detail = await api.get('/api/networks/e2e_net/details')
    expect(detail.status).toBe(200)
    expect(detail.data.name).toBe('e2e_net')
    expect((await api.del('/api/networks/e2e_net')).status).toBe(200)
    expect((await api.del('/api/networks/bridge')).status).toBe(409)
  })
})

test.describe('端口与仓库', () => {
  test('端口范围、占用展示、预约、备注、导入与释放', async ({ api }) => {
    expect((await api.put('/api/ports/range', { start: 100, end: 50 })).status).toBe(400)
    expect((await api.put('/api/ports/range', { start: 8075, end: 8095 })).status).toBe(200)
    const initial = await api.get('/api/ports')
    expect(initial.status).toBe(200)
    expect(initial.data.start).toBe(8075)
    expect(initial.data.ports.find(item => item.port === 8080 && item.protocol === 'tcp').source).toBe('容器')

    expect((await api.post('/api/ports/reservations', { port: 8088, protocol: 'tcp', owner: 'media', expiresInMinutes: 0 })).status).toBe(200)
    expect((await api.post('/api/ports/reservations', { port: 8088, protocol: 'tcp', owner: 'dup', expiresInMinutes: 0 })).status).toBe(409)
    expect((await api.put('/api/ports/note', { port: 8088, protocol: 'tcp', note: '媒体服务' })).status).toBe(200)
    expect((await api.post('/api/ports/reservations/import', { reservations: [{ port: 8089, protocol: 'udp', owner: 'discovery', expiresInMinutes: 60 }, { port: 8090, protocol: 'tcp', owner: 'queue', expiresInMinutes: 0 }] })).status).toBe(201)
    const ports = (await api.get('/api/ports')).data.ports
    expect(ports.find(item => item.port === 8088).reservedBy).toBe('media')
    expect(ports.find(item => item.port === 8088).note).toBe('媒体服务')
    expect(ports.find(item => item.port === 8089).reservedBy).toBe('discovery')
    expect((await api.del('/api/ports/reservations', { port: 8088, protocol: 'tcp' })).status).toBe(200)
    expect((await api.get('/api/ports')).data.ports.find(item => item.port === 8088)?.reservedBy).toBeFalsy()
  })

  test('仓库登录、凭据列表移除与镜像源配置', async ({ api }) => {
    expect((await api.get('/api/registries')).data).toMatchObject({ registries: [], mirrors: [] })
    expect((await api.post('/api/registries/login', { registry: 'ghcr.io', username: 'tester', password: 'token-value' })).status).toBe(200)
    const registries = (await api.get('/api/registries')).data.registries
    expect(registries).toEqual([expect.objectContaining({ registry: 'ghcr.io', username: 'tester' })])
    expect((await api.put('/api/registries/mirrors', { mirrors: ['https://mirror.example.com', 'https://mirror.example.com'] })).data.mirrors).toEqual(['https://mirror.example.com'])
    expect((await api.get('/api/registries')).data.mirrors).toEqual(['https://mirror.example.com'])
    expect((await api.del('/api/registries/ghcr.io')).status).toBe(200)
    expect((await api.get('/api/registries')).data.registries).toEqual([])
  })
})
