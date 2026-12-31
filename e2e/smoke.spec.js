import { test, expect, defaultPassword } from './support/app.js'

test.describe('冒烟', () => {
  test('API 登录、会话和容器列表', async ({ app, api }) => {
    const session = await api.get('/api/session')
    expect(session.status).toBe(200)
    expect(session.data.authenticated).toBe(true)

    const containers = await api.get('/api/containers')
    expect(containers.status).toBe(200)
    expect(JSON.stringify(containers.data)).toContain('nginx:1.27')
    expect(JSON.stringify(containers.data)).toContain('worker')

    const page = await app.client.request('GET', '/api/session', undefined, { cookie: false })
    expect(page.status).toBe(200)
  })

  test('浏览器登录并看到容器', async ({ page, app }) => {
    await page.goto(app.baseURL + '/')
    await expect(page.getByPlaceholder('输入密码')).toBeVisible()
    await page.getByPlaceholder('输入密码').fill(defaultPassword)
    await page.getByRole('button', { name: '进入控制台' }).click()
    await expect(page.getByText('nginx:1.27').first()).toBeVisible()
    await expect(page.getByText('web', { exact: true }).first()).toBeVisible()
  })
})
