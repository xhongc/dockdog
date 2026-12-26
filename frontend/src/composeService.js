import { isMap, parseDocument, stringify } from 'yaml'

export const serviceFields = ['image', 'container_name', 'restart', 'ports', 'volumes', 'environment', 'networks', 'depends_on']
const scalarFields = new Set(serviceFields.slice(0, 3))

export function serviceFieldText(service, field) {
  const node = service.get(field, true)
  if (node === undefined) return ''
  return scalarFields.has(field) ? String(service.get(field) ?? '') : stringify(node).trimEnd()
}

export function editComposeService(yaml, name, changes) {
  const document = parseDocument(yaml)
  const service = document.getIn(['services', name], true)
  if (document.errors.length || !isMap(service)) throw new Error('Invalid Compose YAML')
  for (const field of serviceFields) {
    if (!Object.hasOwn(changes, field)) continue
    const value = changes[field].trim()
    if (!value) service.delete(field)
    else if (scalarFields.has(field)) service.set(field, value)
    else {
      const parsed = parseDocument(value)
      if (parsed.errors.length || !Array.isArray(parsed.toJS()) && !(['environment', 'networks', 'depends_on'].includes(field) && isMap(parsed.contents))) {
        throw new Error(field)
      }
      service.set(field, parsed.contents)
    }
  }
  return document.toString()
}
