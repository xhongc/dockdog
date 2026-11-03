export function collectAgentAnswers(fields, answers) {
  const values = {}, secrets = {}
  for (const field of fields) {
    const value = (answers[field.key] || '').trim()
    if (!value) continue
    if (field.type === 'password') {
      const marker = `DOCKDOG_SECRET_${field.key.toUpperCase()}`
      values[field.key] = marker
      secrets[marker] = value
    } else values[field.key] = value
  }
  return { values, secrets }
}

export function materializeAgentDraft(draft, secrets) {
  if (/DOCKDOG_SECRET_[A-Z0-9_]+/.test(draft.yaml + draft.override)) throw new Error('密码标记出现在 Compose 配置中，请让 Agent 改用 .env')
  const found = new Set()
  const environment = (draft.environment || '').split('\n').map(line => {
    const match = line.match(/^([A-Za-z_][A-Za-z0-9_]*)=(DOCKDOG_SECRET_[A-Z0-9_]+)$/)
    if (!match) return line
    if (!Object.hasOwn(secrets, match[2])) throw new Error('密码未填写完整，请补充后再审阅')
    found.add(match[2])
    return `${match[1]}=${JSON.stringify(secrets[match[2]])}`
  }).join('\n')
  if (Object.keys(secrets).some(marker => !found.has(marker)) || /DOCKDOG_SECRET_[A-Z0-9_]+/.test(environment)) throw new Error('密码没有正确写入 .env，请让 Agent 重新生成配置')
  return { ...draft, environment }
}
