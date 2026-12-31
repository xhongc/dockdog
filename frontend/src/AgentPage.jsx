import { useConfirm } from './ConfirmDialog.jsx'
import { language, t } from './i18n.js'
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import Markdown from 'react-markdown'
import remarkGfm from 'remark-gfm'
import { AlertTriangle, ArrowUpRight, Ban, Check, ChevronDown, Clock3, History, Loader2, MessageSquare, Plus, RefreshCw, Send, Settings2, ShieldAlert, ShieldCheck, Terminal, Wrench, X } from 'lucide-react'

const sessionStorageKey = 'dockdog.agent.session'
const messageMarkdownPlugins = [remarkGfm]

function MessageMarkdown({ children, className = '' }) {
  return <div className={`aw-markdown ${className}`}>
    <Markdown remarkPlugins={messageMarkdownPlugins} skipHtml disallowedElements={['img']}>{children}</Markdown>
  </div>
}
const savedSessionId = () => { try { return sessionStorage.getItem(sessionStorageKey) || '' } catch { return '' } }
const storeSessionId = id => { try { if (id) sessionStorage.setItem(sessionStorageKey, id); else sessionStorage.removeItem(sessionStorageKey) } catch {} }

const runStatus = {
  queued: [t("排队中"), 'is-busy'],
  running: [t("执行中"), 'is-busy'],
  awaiting_approval: [t("等待审批"), 'is-warn'],
  completed: [t("已完成"), 'is-ok'],
  failed: [t("失败"), 'is-err'],
}
const stepStatus = {
  pending: [t("等待审批"), 'is-warn'],
  completed: [t("已完成"), 'is-ok'],
  rejected: [t("已拒绝"), 'is-muted'],
  error: [t("失败"), 'is-err'],
}
const isLive = status => status === 'queued' || status === 'running'
const isBusy = status => isLive(status) || status === 'awaiting_approval'
const examples = [
  t("帮我部署一个音乐刮削软件 music_tag_web"),
  t("检查 NAS 上运行中的容器和资源占用"),
  t("列出所有 Compose 项目及端口占用"),
  t("帮我给 music_tag_web 设置每天自动更新"),
]
const composerExample = (() => {
  const key = 'dockdog.agent.example'
  try {
    const previous = sessionStorage.getItem(key)
    const next = previous === null ? 0 : (Number(previous) + 1) % examples.length
    sessionStorage.setItem(key, String(next))
    return examples[next] ?? examples[0]
  } catch {
    return examples[0]
  }
})()
const pretty = value => {
  if (value === undefined || value === null || value === '') return ''
  if (typeof value === 'string') return value
  try { return JSON.stringify(value, null, 2) } catch { return String(value) }
}
const hasValue = value => value !== undefined && value !== null && value !== '' && !(typeof value === 'object' && !Array.isArray(value) && Object.keys(value).length === 0)
const scopeLabel = { read: t("只读"), operate: t("运维"), deploy: t("部署") }

function StatusChip({ map, status }) {
  const [label, tone] = map[status] || [status, 'is-muted']
  return <span className={`aw-chip ${tone}`}><i />{label}</span>
}

function RunCard({ run, approverBusy, onDecide }) {
  const [statusLabel, statusTone] = runStatus[run.status] || [run.status, 'is-muted']
  const live = isLive(run.status)
  return <article className="aw-turn">
    <div className="aw-prompt"><span>{t("你")}</span><MessageMarkdown>{run.prompt}</MessageMarkdown></div>
    <div className="aw-agent">
      <div className="aw-agent-head">
        <span className="aw-agent-mark">D</span>
        <div><strong>Dockdog Agent</strong><small>{run.model || t("模型")} · {new Date(run.createdAt).toLocaleTimeString(language)}</small></div>
        <span className={`aw-chip ${statusTone}`}>{live && <Loader2 size={11} className="spin"/>}{!live && <i />}{statusLabel}</span>
      </div>
      {!!run.steps?.length && <ol className="aw-steps">
        {run.steps.map((step, index) => {
          const [label, tone] = stepStatus[step.status] || [step.status, 'is-muted']
          const Icon = step.status === 'completed' ? Check : step.status === 'rejected' ? Ban : step.status === 'error' ? X : Clock3
          return <li className={`aw-step ${tone}`} key={`${step.callId || step.name}-${index}`}>
            <span className="aw-step-icon"><Icon size={13}/></span>
            <div className="aw-step-body">
              <div className="aw-step-title">
                <strong>{step.title || step.name}</strong>
                <code>{step.name}</code>
                {step.risk === 'high' && <span className="aw-risk">{t("高风险")}</span>}
                {step.scope && <span className="aw-scope">{scopeLabel[step.scope] || step.scope}</span>}
                <span className="aw-step-state">{label}</span>
              </div>
              {(hasValue(step.arguments) || hasValue(step.preview) || hasValue(step.result) || step.error) && <details className="aw-step-detail">
                <summary>{t("查看详情")}</summary>
                {hasValue(step.arguments) && <><span>{t("调用参数（已脱敏）")}</span><pre>{pretty(step.arguments)}</pre></>}
                {hasValue(step.preview) && <><span>{t("操作预览")}</span><pre>{pretty(step.preview)}</pre></>}
                {step.error && <><span>{t("错误")}</span><pre className="is-error">{step.error}</pre></>}
                {hasValue(step.result) && <><span>{t("执行结果")}</span><pre>{pretty(step.result)}</pre></>}
              </details>}
            </div>
          </li>
        })}
      </ol>}
      {run.status === 'awaiting_approval' && !!run.pending?.length && <ApprovalCard run={run} busy={approverBusy} onDecide={onDecide}/>}
      {run.reply && <MessageMarkdown className="aw-reply">{run.reply}</MessageMarkdown>}
      {run.error && <div className="aw-run-error" role="alert"><AlertTriangle size={14}/><span>{run.error}</span></div>}
    </div>
  </article>
}

function secretLabel(name) {
  return name.replace(/^DOCKDOG_SECRET_/, '').replace(/_/g, ' ')
}

function ApprovalCard({ run, busy, onDecide }) {
  const [decisions, setDecisions] = useState({})
  const [secrets, setSecrets] = useState({})
  const pendingKey = run.pending.map(call => call.id).join(',')
  useEffect(() => { setDecisions({}); setSecrets({}) }, [run.id, pendingKey])
  const complete = run.pending.every(call => Object.hasOwn(decisions, call.id))
  const secretsReady = run.pending.every(call => decisions[call.id] !== true || (call.secrets || []).every(name => Boolean((secrets[call.id]?.[name] || '').trim())))
  const toggle = (id, value) => setDecisions(current => ({ ...current, [id]: value }))
  const setSecret = (callId, name, value) => setSecrets(current => ({ ...current, [callId]: { ...(current[callId] || {}), [name]: value } }))
  const submit = () => {
    const payload = {}
    run.pending.forEach(call => {
      if (decisions[call.id] === true && call.secrets?.length) {
        payload[call.id] = Object.fromEntries(call.secrets.map(name => [name, secrets[call.id]?.[name] ?? '']))
      }
    })
    onDecide(run, decisions, payload)
  }
  return <section className="aw-approval" aria-label={t("待审批操作")}>
    <div className="aw-approval-head">
      <ShieldAlert size={17}/>
      <div><strong>{t("需要你的审批")}</strong><p>{t("以下高风险操作正在等待你的决定。逐项决定后提交；如配置中有密钥占位符，请在这里填写对应值。")}</p></div>
    </div>
    {run.pending.map(call => <div className="aw-call" key={call.id}>
      <div className="aw-call-head">
        <div><strong>{call.title || call.name}</strong><code>{call.name}</code></div>
        <span className="aw-risk">{t("高风险")}</span>
      </div>
      <p className="aw-call-desc">{call.description}</p>
      {hasValue(call.arguments) && <div className="aw-call-block"><span>{t("调用参数（敏感值已隐藏）")}</span><pre>{pretty(call.arguments)}</pre></div>}
      {hasValue(call.preview) && <div className="aw-call-block"><span>{t("操作影响预览")}</span><pre>{pretty(call.preview)}</pre></div>}
      {!!call.secrets?.length && <div className="aw-call-block aw-secrets">
        <span>{t("需要你填写的密钥（仅用于本次执行，不保存、不发送给模型）")}</span>
        {call.secrets.map(name => <label className="aw-secret-field" key={name}>
          <span>{secretLabel(name)} <code>{name}</code></span>
          <input type="password" value={secrets[call.id]?.[name] || ''} onChange={event => setSecret(call.id, name, event.target.value)} autoComplete="new-password" spellCheck={false} placeholder={decisions[call.id] === false ? t("已拒绝，无需填写") : t("输入密钥值，随审批一起提交")} disabled={busy || decisions[call.id] === false} aria-label={t("{0} 的值", secretLabel(name))}/>
        </label>)}
      </div>}
      {!!call.reusedSecrets?.length && <div className="aw-call-block aw-reused-secrets">
        <span>{t("将沿用项目当前保存的密钥（不显示明文，也不发送给模型）")}</span>
        <ul>{call.reusedSecrets.map(name => <li key={name}>{secretLabel(name)} <code>{name}</code></li>)}</ul>
      </div>}
      <div className="aw-decision" role="group" aria-label={t("审批 {0}", call.title || call.name)}>
        <button type="button" className={`aw-vote approve ${decisions[call.id] === true ? 'selected' : ''}`} aria-pressed={decisions[call.id] === true} onClick={() => toggle(call.id, true)} disabled={busy}><Check size={14}/>{t("批准执行")}</button>
        <button type="button" className={`aw-vote reject ${decisions[call.id] === false ? 'selected' : ''}`} aria-pressed={decisions[call.id] === false} onClick={() => toggle(call.id, false)} disabled={busy}><Ban size={14}/>{t("拒绝")}</button>
      </div>
    </div>)}
    <div className="aw-approval-foot">
      <small>{t("审批参数与密钥只保留在服务进程内存中，不写入记录、不发送给模型；Dockdog 重启后该请求会失效。")}</small>
      <button type="button" className="primary-button" disabled={busy || !complete || !secretsReady} onClick={submit}>{busy ? <Loader2 size={14} className="spin"/> : <ShieldCheck size={14}/>}{t("提交审批决定")}</button>
    </div>
  </section>
}

function Capabilities({ manifest, tab, setTab, history, currentSessionId, onOpenSession, onRefreshHistory, historyBusy }) {
  return <aside className="aw-side panel">
    <div className="aw-tabs" role="tablist">
      <button type="button" role="tab" aria-selected={tab === 'tools'} className={tab === 'tools' ? 'active' : ''} onClick={() => setTab('tools')}><Wrench size={14}/>{t("能力目录")}{manifest?.tools?.length ? <span>{manifest.tools.length}</span> : null}</button>
      <button type="button" role="tab" aria-selected={tab === 'history'} className={tab === 'history' ? 'active' : ''} onClick={() => setTab('history')}><History size={14}/>{t("历史会话")}</button>
    </div>
    {tab === 'tools' && <div className="aw-tab-body">
      {!manifest && <p className="aw-side-note">{t("正在读取能力清单…")}</p>}
      {manifest && <>
        <p className="aw-side-note">{manifest.runtime?.yolo ? t("YOLO 模式已开启：模型可通过下列受控工具操作 NAS，高风险工具会自动执行，仅缺少新密钥时等待你填写。") : <>{t("模型只能通过下列受控工具操作 NAS，")}<b>{t("高风险")}</b>{t("工具必须经你审批。")}</>}</p>
        <ul className="aw-tool-list">
          {(manifest.tools || []).map(tool => <li className="aw-tool" key={tool.name}>
            <details>
              <summary>
                <span className="aw-tool-title"><strong>{tool.title || tool.name}</strong><code>{tool.name}</code></span>
                <span className="aw-tool-tags">{tool.risk === 'high' ? <span className="aw-risk">{t("高风险")}</span> : <span className="aw-scope">{t("只读/低风险")}</span>}<span className="aw-scope">{scopeLabel[tool.scope] || tool.scope}</span></span>
              </summary>
              <p>{tool.description}</p>
              {tool.parameters && <pre>{pretty(tool.parameters)}</pre>}
            </details>
          </li>)}
        </ul>
        <details className="aw-connect">
          <summary><Terminal size={14}/>{t("外部 Agent 接入")}</summary>
          <p>{t("协议")} <code>{manifest.agentProtocol}</code>{t("，使用")} <code>Authorization: Bearer &lt;DOCKDOG_AGENT_TOKEN&gt;</code> {t("调用，仅可访问")} <code>/api/agent/*</code>。</p>
          <p>{manifest.auth?.bearerToken ? t("服务端已配置访问令牌。") : t("服务端尚未配置 DOCKDOG_AGENT_TOKEN，目前只有浏览器登录会话可以访问。")} {t("访问令牌可以发起运行和调用工具，但不能自行审批：")}<code>/api/agent/runs/&#123;id&#125;/approve</code> {t("会返回")} <code>403</code>。</p>
          <p>{t("审批必须由已登录的浏览器会话，或单独配置的")} <code>DOCKDOG_AGENT_APPROVAL_TOKEN</code> {t("完成（该令牌只能查看运行记录和提交审批）。")}{manifest.auth?.approvalToken ? t("服务端已配置审批令牌。") : t("服务端尚未配置审批令牌。")}</p>
          <ul>{Object.entries(manifest.endpoints || {}).map(([key, value]) => <li key={key}><code>{value}</code></li>)}</ul>
        </details>
      </>}
    </div>}
    {tab === 'history' && <div className="aw-tab-body">
      <div className="aw-history-head"><span className="aw-side-note">{t("最近的 Agent 会话")}</span><button type="button" className="icon-button" aria-label={t("刷新历史会话")} title={t("刷新历史会话")} onClick={onRefreshHistory} disabled={historyBusy}>{historyBusy ? <Loader2 size={14} className="spin"/> : <RefreshCw size={14}/>}</button></div>
      {!history.length && <p className="aw-side-note">{t("还没有历史会话。")}</p>}
      <ul className="aw-history-list">{history.map(item => <li key={item.sessionId}>
        <button type="button" className={`aw-history-row ${item.sessionId === currentSessionId ? 'active' : ''}`} onClick={() => onOpenSession(item.sessionId)} disabled={historyBusy}>
          <span className="aw-history-prompt">{item.prompt || t("（无标题）")}</span>
          <small>{new Date(item.updatedAt).toLocaleString(language)} · <StatusChip map={runStatus} status={item.status}/></small>
        </button>
      </li>)}</ul>
    </div>}
  </aside>
}

export default function AgentPage({ api, expanded, setExpanded, onOpenSettings, onLauncher }) {
  const confirmAction = useConfirm()
  const [manifest, setManifest] = useState(null)
  const [manifestError, setManifestError] = useState('')
  const [sessionId, setSessionId] = useState(savedSessionId)
  const [runs, setRuns] = useState([])
  const [activeRunId, setActiveRunId] = useState('')
  const [input, setInput] = useState('')
  const [sending, setSending] = useState(false)
  const [approvingId, setApprovingId] = useState('')
  const [error, setError] = useState('')
  const [tab, setTab] = useState('tools')
  const [history, setHistory] = useState([])
  const [historyBusy, setHistoryBusy] = useState(false)
  const thread = useRef(null)
  const followReply = useRef(true)
  const dock = useRef(null)
  const toggle = useRef(null)
  const composer = useRef(null)
  const edge = useRef(null)
  const [docked, setDocked] = useState(onLauncher)
  useEffect(() => {
    if (onLauncher && !expanded) setDocked(true)
  }, [onLauncher])
  const [showTools, setShowTools] = useState(false)

  useEffect(() => {
    const viewport = window.visualViewport
    if (!viewport) return
    const resize = () => {
      dock.current?.style.setProperty('--agent-keyboard', `${Math.max(0, window.innerHeight - viewport.height - viewport.offsetTop)}px`)
      dock.current?.style.setProperty('--agent-viewport', `${viewport.height}px`)
    }
    resize()
    viewport.addEventListener('resize', resize)
    viewport.addEventListener('scroll', resize)
    return () => {
      viewport.removeEventListener('resize', resize)
      viewport.removeEventListener('scroll', resize)
    }
  }, [])

  const loadHistory = async () => {
    setHistoryBusy(true)
    try {
      const data = await api('/api/agent/runs?limit=60')
      const latest = new Map()
      for (const run of data.runs || []) {
        if (!run.sessionId) continue
        const existing = latest.get(run.sessionId)
        if (!existing || new Date(run.updatedAt) > new Date(existing.updatedAt)) latest.set(run.sessionId, run)
      }
      setHistory([...latest.values()].sort((a, b) => new Date(b.updatedAt) - new Date(a.updatedAt)).map(run => ({ sessionId: run.sessionId, prompt: run.prompt, status: run.status, updatedAt: run.updatedAt })))
    } catch { /* history is secondary; manifest errors already surface connectivity */ } finally { setHistoryBusy(false) }
  }

  const openSession = async id => {
    if (!id) return
    setHistoryBusy(true); setError('')
    try {
      const data = await api(`/api/agent/runs?sessionId=${encodeURIComponent(id)}&limit=20`)
      const list = data.runs || []
      followReply.current = true
      setSessionId(id); storeSessionId(id)
      setRuns(list)
      const live = [...list].reverse().find(run => isLive(run.status))
      setActiveRunId(live ? live.id : (list[list.length - 1]?.id || ''))
      setTab('history')
      setShowTools(false)
    } catch (failure) { setError(failure.message) } finally { setHistoryBusy(false) }
  }

  useEffect(() => {
    let cancelled = false
    api('/api/agent/manifest').then(data => { if (!cancelled) { setManifest(data); setManifestError('') } }).catch(failure => { if (!cancelled) setManifestError(failure.message) })
    loadHistory()
    const saved = savedSessionId()
    if (saved) {
      api(`/api/agent/runs?sessionId=${encodeURIComponent(saved)}&limit=20`).then(data => {
        if (cancelled) return
        const list = data.runs || []
        setRuns(list)
        const live = [...list].reverse().find(run => isLive(run.status))
        if (live) setActiveRunId(live.id)
      }).catch(() => {})
    }
    return () => { cancelled = true }
  }, [])

  const activeRun = runs.find(run => run.id === activeRunId && isLive(run.status)) || null
  const busyRun = useMemo(() => [...runs].reverse().find(run => isBusy(run.status)) || null, [runs])
  const sessionBusy = Boolean(busyRun) || sending

  useLayoutEffect(() => {
    if (expanded && !docked && followReply.current && thread.current) {
      thread.current.scrollTop = thread.current.scrollHeight
    }
  }, [runs, expanded, showTools, docked])

  useEffect(() => {
    if (expanded) setDocked(false)
  }, [expanded])

  const activeRunID = activeRun?.id
  useEffect(() => {
    if (!activeRunID) return undefined
    let cancelled = false
    let timer
    const poll = async () => {
      try {
        const data = await api(`/api/agent/runs/${activeRunID}`)
        if (cancelled) return
        setRuns(current => current.map(run => run.id === data.run.id ? data.run : run))
        if (isLive(data.run.status)) timer = setTimeout(poll, 800)
      } catch (failure) {
        if (!cancelled) setError(failure.message)
      }
    }
    timer = setTimeout(poll, 800)
    return () => { cancelled = true; clearTimeout(timer) }
  }, [activeRunID])

  const replaceRun = run => setRuns(current => current.some(item => item.id === run.id) ? current.map(item => item.id === run.id ? run : item) : [...current, run])

  const send = async text => {
    const message = (text ?? input).trim()
    if (!message || sessionBusy) return
    setExpanded(true)
    setShowTools(false)
    setSending(true); setError('')
    try {
      const data = await api('/api/agent/runs', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ message, sessionId }) })
      const run = data.run
      followReply.current = true
      if (run.sessionId && run.sessionId !== sessionId) { setSessionId(run.sessionId); storeSessionId(run.sessionId) }
      replaceRun(run); setActiveRunId(run.id); setInput('')
      loadHistory()
    } catch (failure) { setError(failure.message) } finally { setSending(false) }
  }

  const decide = async (run, decisions, secrets = {}) => {
    setApprovingId(run.id); setError('')
    try {
      const data = await api(`/api/agent/runs/${run.id}/approve`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ decisions, secrets }) })
      replaceRun(data.run); setActiveRunId(run.id)
    } catch (failure) {
      setError(failure.message.includes('过期') ? t("{0}（待审批参数不会写入数据库，请重新发起任务）", failure.message) : failure.message)
      try { const fresh = await api(`/api/agent/runs/${run.id}`); replaceRun(fresh.run) } catch { /* keep previous snapshot */ }
    } finally { setApprovingId('') }
  }

  const resetConversation = async () => {
    if (busyRun) return
    if (runs.length && !await confirmAction(t("新建 Agent 对话？当前对话视图会清空，历史记录仍会保留。"))) return
    setSessionId(''); storeSessionId(''); setRuns([]); setActiveRunId(''); setInput(''); setError('')
    setShowTools(false)
    followReply.current = true
    composer.current?.focus()
  }

  const submitMessage = event => { event.preventDefault(); send() }
  const onComposerKey = event => { if (event.key === 'Enter' && !event.shiftKey && !event.nativeEvent.isComposing) { event.preventDefault(); send() } }
  const configured = manifest?.runtime?.configured
  const awaitingApproval = busyRun?.status === 'awaiting_approval'
  const openApproval = () => {
    followReply.current = true
    setShowTools(false)
    setExpanded(true)
    requestAnimationFrame(() => {
      if (thread.current) thread.current.scrollTop = thread.current.scrollHeight
    })
  }
  const collapse = () => {
    setExpanded(false)
    toggle.current?.focus()
  }

  return <section className={`agent-dock${expanded ? ' is-expanded' : ''}${docked ? ' is-docked' : ''}`} ref={dock} aria-label="Agent" onKeyDown={event => {
    if (event.key === 'Escape' && !event.nativeEvent.isComposing && expanded) {
      event.stopPropagation()
      collapse()
    }
  }}>
    {docked && <button ref={edge} type="button" className={`agent-edge${awaitingApproval ? ' needs-approval' : ''}`} aria-label={awaitingApproval ? t("Agent 有待审批任务") : t("恢复 Agent 输入栏")} title={awaitingApproval ? t("查看待审批任务") : t("恢复 Agent 输入栏")} onClick={() => {
      setDocked(false)
      if (awaitingApproval) openApproval()
      requestAnimationFrame(() => toggle.current?.focus())
    }}>{awaitingApproval ? <ShieldAlert size={14}/> : <MessageSquare size={14}/>}</button>}
    <div className="agent-dock-panel" id="agent-dock-panel" hidden={!expanded || docked}>
    <header className="aw-main-head">
      <div><strong>Agent</strong><span className={`aw-session-state ${busyRun ? 'is-busy' : ''}`}>{awaitingApproval ? t("待审批") : busyRun ? t("执行中") : sessionId ? t("当前会话") : t("新会话")}</span></div>
      <div className="agent-dock-actions">
        <button type="button" className="icon-button" aria-label={t("会话历史和能力目录")} title={t("会话历史和能力目录")} aria-pressed={showTools} onClick={() => setShowTools(!showTools)}><History size={15}/></button>
        <button type="button" className="icon-button" aria-label={t("新建对话")} title={t("新建对话")} onClick={resetConversation} disabled={sessionBusy}><Plus size={15}/></button>
        <button type="button" className="icon-button" aria-label={t("收起会话")} title={t("收起会话")} onClick={collapse}><ChevronDown size={15}/></button>
      </div>
    </header>
    {manifestError && <div className="aw-banner is-error" role="alert"><AlertTriangle size={17}/><div><strong>{t("无法连接 Agent 服务")}</strong><p>{manifestError}</p></div></div>}
    {manifest && !configured && <div className="aw-banner is-warn"><Settings2 size={17}/><div><strong>{t("尚未配置 Agent 模型")}</strong><p>{t("请在设置中填写模型名称和 OpenAI 兼容 API 地址，并在服务端环境变量中提供")} <code>DOCKDOG_AI_API_KEY</code>{t("。未配置前仍可浏览能力目录。")}</p></div><button type="button" className="primary-button" onClick={onOpenSettings}>{t("前往设置")} <ArrowUpRight size={14}/></button></div>}
    {manifest && manifest.runtime?.yolo && <div className="aw-banner is-danger" role="alert"><AlertTriangle size={17}/><div><strong>{t("YOLO 模式已开启")}</strong><p>{t("高风险操作会在预览后自动执行，不再逐项等待你的审批；仅当需要你填写新的密钥时才会暂停。")}</p></div></div>}

    {showTools && <Capabilities manifest={manifest} tab={tab} setTab={setTab} history={history} currentSessionId={sessionId} onOpenSession={openSession} onRefreshHistory={loadHistory} historyBusy={historyBusy}/>}
        <div className="aw-thread" ref={thread} hidden={showTools} aria-live="polite" onScroll={event => {
          const { scrollHeight, scrollTop, clientHeight } = event.currentTarget
          if (clientHeight) followReply.current = scrollHeight - scrollTop - clientHeight <= 2
        }}>
          {!runs.length && <div className="aw-empty">
            <span className="aw-empty-icon"><ShieldCheck size={24}/></span>
            <strong>{t("交给 Agent 一个 NAS 运维任务")}</strong>
            <p>{manifest?.runtime?.yolo ? t("它会先读取状态、按需调用工具；YOLO 模式已开启，高风险写操作会在预览后自动执行。试试：") : t("它会先读取状态、按需调用工具；任何高风险写操作都会先给出预览，等你批准后才执行。试试：")}</p>
            <div className="aw-examples">{examples.map(example => <button type="button" key={example} className="aw-example" onClick={() => send(example)} disabled={sessionBusy || !configured}>{example}<ArrowUpRight size={13}/></button>)}</div>
          </div>}
          {runs.map(run => <RunCard key={run.id} run={run} approverBusy={approvingId === run.id} onDecide={decide}/>)}
        </div>
        {error && <div className="form-error aw-error" role="alert">{error}</div>}
    </div>
        <form className="aw-composer" hidden={docked} onSubmit={submitMessage}>
          <button ref={toggle} type="button" className="icon-button agent-dock-toggle" aria-controls="agent-dock-panel" aria-expanded={expanded} aria-label={expanded ? t("收起 Agent") : t("展开 Agent")} title={expanded ? t("收起 Agent") : t("展开 Agent")} onClick={() => setExpanded(!expanded)}><MessageSquare size={16}/></button>
          {awaitingApproval
            ? <button type="button" className="agent-dock-approval" onClick={openApproval}><ShieldAlert size={16}/>{t("查看待审批任务")}<ArrowUpRight size={14}/></button>
            : <>
              <textarea ref={composer} aria-label={t("让 Agent 排查容器、部署应用或安排自动更新")} value={input} onChange={event => setInput(event.target.value)} onKeyDown={onComposerKey} placeholder={sessionBusy ? t("Agent 正在执行…") : composerExample} maxLength={8000} rows={expanded ? 2 : 1} readOnly={sessionBusy}/>
              <button type="submit" className="primary-button" aria-label={t("发送任务")} title={t("发送任务（Enter）")} disabled={sessionBusy || !input.trim() || !configured}>{sessionBusy ? <Loader2 size={16} className="spin"/> : <Send size={16}/>}</button>
            </>}
        </form>
    {!docked && <button type="button" className="agent-dock-hide" aria-label={t("将 Agent 收到右侧")} title={t("收到右侧")} onClick={() => {
      setExpanded(false)
      setDocked(true)
      requestAnimationFrame(() => edge.current?.focus())
    }}><X size={13}/></button>}
  </section>
}
