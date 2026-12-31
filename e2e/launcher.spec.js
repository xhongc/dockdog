import { test, expect } from './support/app.js'

test.describe('应用导航发布', () => {
  test('发布、查询、修改、删除与校验', async ({ api }) => {
    expect((await api.get('/api/launcher/publications')).data.apps).toEqual([])
    expect((await api.post('/api/launcher/publications', { name: 'Bad', url: 'ftp://example.com', group: '工具', iconName: 'app' })).status).toBe(400)
    expect((await api.post('/api/launcher/publications', { name: 'Bad', url: 'http://127.0.0.1:3000', group: '工具', iconName: '../bad' })).status).toBe(400)
    const created = await api.post('/api/launcher/publications', { name: '音乐服务', url: 'http://127.0.0.1:3000', group: '媒体', iconName: 'music' })
    expect(created.status).toBe(201)
    expect(created.data).toMatchObject({ name: '音乐服务', url: 'http://127.0.0.1:3000/', group: '媒体', iconName: 'music' })
    const id = created.data.id
    expect((await api.get('/api/launcher/publications')).data.apps).toHaveLength(1)
    expect((await api.post('/api/launcher/publications', { name: '音乐服务', url: 'http://127.0.0.1:3000', group: '媒体', iconName: 'music' })).data.id).toBe(id)

    const patched = await api.patch('/api/launcher/publications/' + id, { name: '音乐服务 Pro', url: 'https://music.example.com/app' })
    expect(patched.status).toBe(200)
    expect(patched.data.after).toMatchObject({ name: '音乐服务 Pro', url: 'https://music.example.com/app', group: '媒体' })
    expect((await api.patch('/api/launcher/publications/' + id, { unknown: 'x' })).status).toBe(400)
    expect((await api.del('/api/launcher/publications/' + id)).status).toBe(200)
    expect((await api.get('/api/launcher/publications')).data.apps).toEqual([])
  })
})
