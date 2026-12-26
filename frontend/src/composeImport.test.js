import test from 'node:test'
import assert from 'node:assert/strict'
import { importComposeBatch, isComposeYAML, prepareComposeImport, readComposeFolder } from './composeImport.js'
import { t } from './i18n.js'

const file = (path, contents) => Object.assign(new File([contents], path.split('/').at(-1)), {
  webkitRelativePath: path,
})
const yaml = 'services: {app: {image: nginx:alpine}}'

test('filters by content and keeps independent Compose projects available for selection', async () => {
  const candidates = await readComposeFolder([
    file('My App/nested/.env', 'KEY=ignored'),
    file('My App/compose.yaml', 'version: 2\nmetadata: settings'),
    file('My App/docker-compose.yml', yaml),
    file('My App/Sound PG.YML', yaml),
    file('My App/.env', 'KEY=value'),
    file('My App/Sound PG.override.yml', 'services: {app: {restart: always}}'),
    file('My App/settings.yml', 'services: {app: {enabled: true}}'),
    file('My App/broken.yml', 'services: ['),
  ])
  assert.deepEqual(candidates.map(({ filename, name }) => [filename, name]), [
    ['docker-compose.yml', 'my-app'],
    ['Sound PG.YML', 'sound-pg'],
  ])
  assert.deepEqual(await prepareComposeImport(candidates[1]), {
    name: 'sound-pg',
    yaml,
    environment: 'KEY=value',
    override: 'services: {app: {restart: always}}',
  })
})

test('rejects folders without root Compose YAML and encoded payloads larger than the API limit', async () => {
  await assert.rejects(readComposeFolder([file('app/nested/compose.yml', yaml)]), {
    message: t('文件夹根目录没有找到可导入的 Docker Compose 配置'),
  })
  const [candidate] = await readComposeFolder([file('app/compose.yml', yaml + '\n'.repeat(1024 * 1024))])
  await assert.rejects(prepareComposeImport(candidate), {
    message: t('配置编码后超过部署请求的 2 MiB 上限，请精简配置'),
  })
  assert.equal(await isComposeYAML('apiVersion: v1\nkind: ConfigMap'), false)
})

test('batch import reports individual failures and continues with the remaining projects', async () => {
  const candidates = await readComposeFolder([
    file('app/already-saved.yml', yaml),
    file('app/new-project.yml', yaml),
    file('app/not-selected.yml', yaml),
  ])
  const saved = []
  const results = await importComposeBatch(candidates.slice(0, 2), async config => {
    if (config.name === 'already-saved') throw new Error('project already exists')
    saved.push(config.name)
  })
  assert.deepEqual(saved, ['new-project'])
  assert.deepEqual([...results], [
    ['already-saved.yml', { imported: false, error: 'project already exists' }],
    ['new-project.yml', { imported: true }],
  ])
})
