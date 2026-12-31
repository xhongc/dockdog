import { test, expect } from './support/app.js'

async function login(page, app) {
  await page.goto(app.baseURL + '/')
  const input = page.getByPlaceholder('输入密码')
  if (await input.count()) {
    await input.fill(app.password)
    await page.getByRole('button', { name: '进入控制台' }).click()
  }
  await expect(page.getByText('nginx:1.27').first()).toBeVisible()
}

test.describe('浏览器关键流程', () => {
  test('登录、登出与容器日志、详情、启停交互', async ({ page, app }) => {
    await page.goto(app.baseURL + '/')
    await page.getByPlaceholder('输入密码').fill('wrong-password')
    await page.getByRole('button', { name: '进入控制台' }).click()
    await expect(page.getByText('密码不正确')).toBeVisible()
    await login(page, app)
    await expect(page.getByText('web', { exact: true }).first()).toBeVisible()

    await page.getByRole('button', { name: '查看 web 日志' }).click()
    await expect(page.getByText('web ready').first()).toBeVisible()

    await page.goto(app.baseURL + '/')
    await page.getByRole('button', { name: '查看 web 详情' }).click()
    await expect(page.getByText('DB_PASSWORD').first()).toBeVisible()
    await expect(page.locator('body')).not.toContainText('topsecret')

    await page.goto(app.baseURL + '/')
    const row = page.getByRole('row').filter({ hasText: 'web' }).first()
    await row.getByTitle('停止').click()
    await page.getByRole('button', { name: /已停止/ }).first().click()
    const stoppedRow = page.getByRole('row').filter({ hasText: 'web' }).first()
    await expect(stoppedRow.getByText(/Exited/).first()).toBeVisible()
    await stoppedRow.getByTitle('启动').click()
    await page.getByRole('button', { name: /运行中/ }).first().click()
    await expect(page.getByRole('row').filter({ hasText: 'web' }).first().getByText(/Up /).first()).toBeVisible()

    await page.getByRole('button', { name: '退出登录' }).click()
    await expect(page.getByPlaceholder('输入密码')).toBeVisible()
  })

  test('各功能页面导航与数据展示', async ({ page, app }) => {
    await login(page, app)
    await page.goto(app.baseURL + '/images')
    await expect(page.getByText('nginx:1.27').first()).toBeVisible()
    await page.goto(app.baseURL + '/volumes')
    await expect(page.getByText('demo_data').first()).toBeVisible()
    await page.goto(app.baseURL + '/networks')
    await expect(page.getByText('demo_net').first()).toBeVisible()
    await page.goto(app.baseURL + '/ports')
    await expect(page.getByRole('heading', { name: '端口管理' })).toBeVisible()
    await page.goto(app.baseURL + '/registries')
    await expect(page.getByRole('heading', { name: '仓库凭据与镜像源' })).toBeVisible()
    await page.goto(app.baseURL + '/updates')
    await expect(page.getByRole('heading', { name: '自动化任务' })).toBeVisible()
    await page.goto(app.baseURL + '/settings')
    await expect(page.getByRole('heading', { name: '设置' })).toBeVisible()
    await page.goto(app.baseURL + '/templates')
    await expect(page.locator('body')).toContainText('Nginx')
  })

  test('设置页保存 YOLO 开关并写入审计', async ({ page, app }) => {
    await login(page, app)
    await page.goto(app.baseURL + '/settings')
    await expect(page.getByRole('heading', { name: '设置' })).toBeVisible()
    await page.getByLabel('模型名称').fill('fake-model-ui')
    await page.getByLabel('API 地址').fill(app.model.url)
    await page.getByLabel(/开启 YOLO 模式/).check()
    await page.getByRole('button', { name: '保存模型设置' }).click()
    await expect(page.getByRole('status')).toContainText('Agent 模型设置已保存')
    await app.client.login()
    const saved = await app.client.get('/api/ai/settings')
    expect(saved.data).toMatchObject({ model: 'fake-model-ui', yolo: true })
    const audit = await app.client.get('/api/security/audit')
    expect(audit.data.events.some(event => event.action === 'ai.settings_updated')).toBe(true)
  })

  test('Agent 面板发送任务并显示模型回复', async ({ page, app }) => {
    await login(page, app)
    await page.getByRole('button', { name: /Agent/ }).first().click()
    const input = page.getByLabel('让 Agent 排查容器、部署应用或安排自动更新')
    await expect(input).toBeVisible()
    await input.fill('你好')
    await page.getByRole('button', { name: '发送任务' }).click()
    await expect(page.getByText('你好，我是测试模型。').first()).toBeVisible({ timeout: 15000 })
  })
})
