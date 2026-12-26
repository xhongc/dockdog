import { useMemo, useState } from 'react'
import { ArrowDownRight, Container, Pencil } from 'lucide-react'
import { isMap, parse, parseDocument } from 'yaml'
import { t } from './i18n.js'
import { editComposeService, serviceFields, serviceFieldText } from './composeService.js'

const entries = value => Array.isArray(value) ? value : value && typeof value === 'object' ? Object.keys(value) : []
const portLabel = port => typeof port === 'object' && port !== null
  ? [port.host_ip, port.published, port.target].filter(value => value != null).join(':') + (port.protocol ? '/' + port.protocol : '')
  : String(port)
const mountLabel = mount => typeof mount === 'object' && mount !== null
  ? [mount.source, mount.target].filter(Boolean).join(' → ')
  : String(mount)

function ServiceEditor({ service, save, close }) {
  const [error, setError] = useState('')
  return <form className="compose-service-editor" onSubmit={event => {
    event.preventDefault()
    const changes = Object.fromEntries([...new FormData(event.currentTarget)].filter(([field, value]) => value !== serviceFieldText(service, field)))
    try {
      if (Object.keys(changes).length) save(changes)
      close()
    } catch (failure) {
      setError(t("无法保存服务配置：{0}", failure.message))
    }
  }}>
    {serviceFields.map((field, index) => <label key={field}>
      <code>{field}</code>
      {index < 3 ? <input name={field} defaultValue={serviceFieldText(service, field)}/>
        : <textarea name={field} rows={3} spellCheck={false} defaultValue={serviceFieldText(service, field)}/>}
    </label>)}
    {error && <p className="form-error" role="alert">{error}</p>}
    <div className="compose-view-switch">
      <button className="primary-button" type="submit">{t("保存服务")}</button>
      <button className="secondary-button" type="button" onClick={close}>{t("取消")}</button>
    </div>
  </form>
}

export default function ComposeTopology({ yaml, idPrefix, onChange, disabled }) {
  const [editing, setEditing] = useState(null)
  const document = useMemo(() => parseDocument(yaml), [yaml])
  const services = useMemo(() => {
    try {
      const config = parse(yaml, { merge: true, logLevel: 'silent' })
      const services = config?.services
      return services && typeof services === 'object' && !Array.isArray(services) ? Object.entries(services) : []
    } catch {
      return null
    }
  }, [yaml])
  if (!services?.length) return <p className="compose-topology-empty">{services ? t("配置中没有服务") : t("无法解析 YAML")}</p>

  return <ul className="compose-topology">
    {services.map(([name, service], index) => {
      const dependencies = entries(service?.depends_on)
      const serviceNode = document.getIn(['services', name], true)
      const fields = [
        [t("端口"), entries(service?.ports).map(portLabel)],
        [t("挂载"), entries(service?.volumes).map(mountLabel)],
        [t("网络"), entries(service?.networks)],
      ]
      return <li className="compose-node" key={name} id={`${idPrefix}-${index}`} tabIndex={-1}>
        <div className="compose-node-header">
          <h3><Container size={16} aria-hidden="true"/>{name}</h3>
          {onChange && !document.errors.length && isMap(serviceNode) && <button type="button" className="icon-button" title={t("编辑 {0}", name)} aria-label={t("编辑 {0}", name)} disabled={disabled} onClick={() => setEditing(editing === name ? null : name)}><Pencil size={15}/></button>}
        </div>
        {editing === name && !disabled && isMap(serviceNode) ? <ServiceEditor key={name} service={serviceNode}
          save={changes => onChange(editComposeService(yaml, name, changes))} close={() => setEditing(null)}/> : <>
        {typeof service?.image === 'string' && <code>{service.image}</code>}
        <dl>
          {fields.filter(([, values]) => values.length).map(([label, values]) => <div key={label}>
            <dt>{label}</dt><dd>{values.map((value, i) => <code key={i}>{String(value)}</code>)}</dd>
          </div>)}
          {dependencies.length > 0 && <div><dt>{t("依赖")}</dt><dd className="compose-edges">
            {dependencies.map(dependency => {
              const target = services.findIndex(([serviceName]) => serviceName === dependency)
              return <span key={String(dependency)}><ArrowDownRight size={14} aria-hidden="true"/>{target >= 0
                ? <a href={`#${idPrefix}-${target}`} onClick={event => {
                  event.preventDefault()
                  document.getElementById(`${idPrefix}-${target}`)?.focus()
                }}>{String(dependency)}</a>
                : <code>{String(dependency)}</code>}</span>
            })}
          </dd></div>}
        </dl></>}
      </li>
    })}
  </ul>
}
