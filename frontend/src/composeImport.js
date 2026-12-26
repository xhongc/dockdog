import { t } from './i18n.js'

const defaultNames = ['compose.yaml', 'compose.yml', 'docker-compose.yaml', 'docker-compose.yml']
const requestLimit = 2 * 1024 * 1024

export function composeImportName(name) {
  return name.toLowerCase().replace(/[^a-z0-9_-]+/g, '-').replace(/^[^a-z0-9]+/, '').slice(0, 63) || 'imported-app'
}

const isMapping = value => value !== null && typeof value === 'object' && !Array.isArray(value)
const composeKeys = new Set(['version', 'name', 'services', 'networks', 'volumes', 'configs', 'secrets', 'include', 'models'])

export async function isComposeYAML(text) {
  const { parse } = await import('yaml')
  try {
    const config = parse(text, { logLevel: 'silent', merge: true })
    if (!isMapping(config) || Object.keys(config).some(key => !composeKeys.has(key) && !key.startsWith('x-'))) return false
    const services = isMapping(config.services) ? Object.entries(config.services).filter(([name]) => !name.startsWith('x-')) : []
    return (services.length > 0 && services.every(([, service]) => isMapping(service))
      && services.some(([, service]) => ['image', 'build', 'extends', 'provider'].some(key => Object.hasOwn(service, key))))
      || (Array.isArray(config.include) && config.include.length > 0)
  } catch {
    return false
  }
}

export async function readComposeFolder(files) {
  const root = files[0]?.webkitRelativePath.split('/')[0]
  const entries = new Map()
  for (const file of files) {
    const [folder, name, ...subpath] = file.webkitRelativePath.split('/')
    if (root && folder === root && name && !subpath.length) entries.set(name, file)
  }

  const candidates = []
  const names = [...new Set([...defaultNames, ...Array.from(entries.keys()).sort()])]
  for (const filename of names) {
    if (!/\.ya?ml$/i.test(filename) || /(?:^|\.)override\.ya?ml$/i.test(filename)) continue
    const file = entries.get(filename)
    if (!file || file.size > requestLimit) continue
    const yaml = await file.text()
    if (!(await isComposeYAML(yaml))) continue

    const stem = filename.replace(/\.ya?ml$/i, '')
    const standard = defaultNames.includes(filename)
    const overrideNames = standard ? [stem, stem === 'compose' ? 'docker-compose' : 'compose'] : [stem]
    const override = overrideNames.flatMap(name => [`${name}.override.yaml`, `${name}.override.yml`])
      .map(name => entries.get(name)).find(Boolean)
    candidates.push({
      filename,
      name: composeImportName(standard ? root : stem),
      yaml,
      environment: entries.get('.env'),
      override,
    })
  }
  if (!candidates.length) throw new Error(t("文件夹根目录没有找到可导入的 Docker Compose 配置"))
  return candidates
}

export async function prepareComposeImport({ name, yaml, environment, override }) {
  if ([environment, override].some(file => file?.size > 1024 * 1024)) {
    throw new Error(t(".env 或覆盖配置不能超过 1 MiB"))
  }
  const config = { name, yaml, environment: await environment?.text() || '', override: await override?.text() || '' }
  const request = JSON.stringify({ ...config, replace: false, confirm: false })
  if (new TextEncoder().encode(request).length > requestLimit) {
    throw new Error(t("配置编码后超过部署请求的 2 MiB 上限，请精简配置"))
  }
  return config
}

export async function importComposeBatch(candidates, save) {
  const results = new Map()
  for (const candidate of candidates) {
    try {
      await save(await prepareComposeImport(candidate))
      results.set(candidate.filename, { imported: true })
    } catch (error) {
      results.set(candidate.filename, { imported: false, error: error.message })
    }
  }
  return results
}
