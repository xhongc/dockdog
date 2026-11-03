import { useEffect, useRef, useState } from 'react'
import { ArrowUpRight, FileCode2, History, RefreshCw, Send, Trash2, WandSparkles, X } from 'lucide-react'
import { collectAgentAnswers, materializeAgentDraft } from './agentDraft.js'

const sessionStorageKey = 'dockdog.agent.session'
const savedSessionId = () => { try { return sessionStorage.getItem(sessionStorageKey) || '' } catch { return '' } }

export default function AgentPage({ api, onDraft, hidden }) {
  const [sessionId, setSessionId] = useState(savedSessionId)
  const [messages, setMessages] = useState([])
  const [fields, setFields] = useState([])
  const [answers, setAnswers] = useState({})
  const [secrets, setSecrets] = useState({})
  const [draft, setDraft] = useState(null)
  const [input, setInput] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [sessions, setSessions] = useState([])
  const [showSessions, setShowSessions] = useState(false)
  const [sessionsBusy, setSessionsBusy] = useState(false)
  const bottom = useRef(null)

  useEffect(() => { if (!hidden) bottom.current?.scrollIntoView({ block: 'end', behavior: 'smooth' }) }, [messages, fields, busy, hidden])

  const ask = async (message, values = {}, nextSecrets = {}) => {
    setBusy(true); setError('')
    try {
      const reply = await api('/api/ai/chat', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ sessionId, message, answers: values }) })
      if (reply.sessionId) { setSessionId(reply.sessionId); try { sessionStorage.setItem(sessionStorageKey, reply.sessionId) } catch {} }
      setMessages([...messages, { role: 'user', content: Object.keys(values).length ? '已提交配置' : message }, { role: 'assistant', content: reply.message }])
      setFields(reply.fields || [])
      setDraft(reply.draft || null)
      setSecrets(current => ({ ...current, ...nextSecrets }))
      setAnswers({})
      setInput('')
    } catch (failure) { setError(failure.message) } finally { setBusy(false) }
  }

  const submitMessage = event => { event.preventDefault(); if (input.trim() && !busy) ask(input.trim()) }
  const submitFields = event => {
    event.preventDefault()
    const { values, secrets: nextSecrets } = collectAgentAnswers(fields, answers)
    ask('已填写表单', values, nextSecrets)
  }

  const reviewDraft = () => {
    if (!draft) return
    try { onDraft(materializeAgentDraft(draft, secrets)) } catch (failure) { setError(failure.message) }
  }

  const loadSessions = async () => {
    setSessionsBusy(true); setError('')
    try { const result = await api('/api/ai/sessions'); setSessions(result.sessions || []); setShowSessions(true) }
    catch (failure) { setError(failure.message) } finally { setSessionsBusy(false) }
  }

  const restoreSession = async id => {
    setSessionsBusy(true); setError('')
    try {
      const restored = await api(`/api/ai/sessions/${encodeURIComponent(id)}`)
      setSessionId(id); try { sessionStorage.setItem(sessionStorageKey, id) } catch {}
      setMessages(restored.turns || []); setFields(restored.fields || []); setDraft(restored.draft || null)
      setAnswers({}); setSecrets({}); setInput(''); setShowSessions(false)
    } catch (failure) { setError(failure.message) } finally { setSessionsBusy(false) }
  }

  const deleteSession = async (event, id) => {
    event.stopPropagation()
    if (!window.confirm('永久删除这段 Agent 对话及其恢复记录？')) return
    setSessionsBusy(true); setError('')
    try {
      await api(`/api/ai/sessions/${encodeURIComponent(id)}`, { method: 'DELETE' })
      setSessions(current => current.filter(item => item.id !== id))
      if (sessionId === id) reset(true)
    } catch (failure) { setError(failure.message) } finally { setSessionsBusy(false) }
  }

  const reset = force => {
    if (!force && messages.length && !window.confirm('新建 Agent 对话？当前草稿和未保存密码会清空。')) return
    setSessionId(''); try { sessionStorage.removeItem(sessionStorageKey) } catch {}
    setMessages([]); setFields([]); setAnswers({}); setSecrets({}); setDraft(null); setInput(''); setError('')
  }

  return <div className="page agent-page" hidden={hidden}>
    <section className="agent-heading"><div><p className="eyebrow">AGENT / DEPLOYMENT</p><h1>Agent 部署</h1></div><div className="agent-heading-actions"><button className="secondary-button" onClick={loadSessions} disabled={busy || sessionsBusy}><History size={15}/>历史会话</button><button className="icon-button" title="新建对话" aria-label="新建对话" onClick={reset} disabled={busy}><RefreshCw size={16}/></button></div></section>
    {showSessions && <section className="agent-session-list"><div className="agent-session-list-head"><strong>历史会话</strong><button className="icon-button" aria-label="关闭历史会话" onClick={() => setShowSessions(false)}><X size={15}/></button></div>{sessionsBusy ? <p>读取会话中…</p> : sessions.length ? sessions.map(item => <div className="agent-session-row" key={item.id}><button className="agent-session-open" onClick={() => restoreSession(item.id)} disabled={sessionsBusy}><strong>{item.preview || item.id}</strong><small>{new Date(item.updatedAt).toLocaleString()} · {item.model || 'pigo session'}</small></button><button className="icon-button" title="删除会话" aria-label="删除会话" onClick={event => deleteSession(event, item.id)} disabled={sessionsBusy}><Trash2 size={14}/></button></div>) : <p>没有已保存的会话</p>}</section>}
    <div className="agent-workspace">
      <section className="agent-conversation" aria-label="Agent 对话">
        <div className="agent-conversation-title"><WandSparkles size={17}/><strong>部署对话</strong><span>{busy ? '正在处理' : '就绪'}</span></div>
        <div className="agent-messages" aria-live="polite">
          {!messages.length && <div className="agent-empty"><WandSparkles size={24}/><strong>{sessionId ? '已恢复上次 Agent 会话' : '想部署什么应用？'}</strong><span>{sessionId ? '继续发送消息，Agent 会接着之前的对话处理。' : '例如：Jellyfin，使用 8096 端口，媒体目录在 /volume1/media。'}</span></div>}
          {messages.map((item, index) => <div className={`agent-message ${item.role}`} key={index}><span>{item.role === 'assistant' ? 'Agent' : '你'}</span><p>{item.content}</p></div>)}
          {busy && <div className="agent-message assistant"><span>Agent</span><p>正在整理配置…</p></div>}
          <div ref={bottom}/>
        </div>
        {!!fields.length && <form className="agent-fields" onSubmit={submitFields}><div className="agent-fields-head"><strong>待填写信息</strong><span>{fields.filter(field => field.required).length} 项必填</span></div>{fields.map(field => <div className="agent-field" key={field.key}><label htmlFor={`agent-${field.key}`}>{field.label}{field.required && <b>必填</b>}</label><div className="agent-field-explain"><p><strong>怎么填</strong>{field.how}</p><p><strong>为什么</strong>{field.why}</p></div>{field.type === 'select' ? <select id={`agent-${field.key}`} required={field.required} value={answers[field.key] || ''} onChange={event => setAnswers({ ...answers, [field.key]: event.target.value })} disabled={busy}><option value="">请选择</option>{field.options.map(option => <option key={option} value={option}>{option}</option>)}</select> : <input id={`agent-${field.key}`} type={field.type === 'port' ? 'number' : field.type === 'password' ? 'password' : 'text'} min={field.type === 'port' ? 1 : undefined} max={field.type === 'port' ? 65535 : undefined} maxLength={field.type === 'port' ? undefined : 2048} required={field.required} placeholder={field.placeholder || ''} value={answers[field.key] || ''} onChange={event => setAnswers({ ...answers, [field.key]: event.target.value })} autoComplete="off" disabled={busy}/>}</div>)}<button className="primary-button" disabled={busy}>提交信息 <ArrowUpRight size={15}/></button></form>}
        {error && <div className="form-error" role="alert">{error}</div>}
        <form className="agent-composer" onSubmit={submitMessage}><textarea aria-label="发送部署需求" value={input} onChange={event => setInput(event.target.value)} placeholder="描述需求，或继续调整配置…" maxLength={4000} disabled={busy}/><button className="primary-button" aria-label="发送消息" title="发送消息" disabled={busy || !input.trim()}><Send size={17}/></button></form>
      </section>
      <aside className="agent-preview" aria-label="Compose 草稿"><div className="agent-preview-head"><FileCode2 size={17}/><strong>Compose 草稿</strong></div>{draft ? <><div className="agent-preview-project"><span>项目</span><strong>{draft.name}</strong></div><pre>{draft.yaml}</pre>{draft.environment && <details><summary>.env</summary><pre>{draft.environment}</pre></details>}{draft.override && <details><summary>compose.override.yml</summary><pre>{draft.override}</pre></details>}{[...new Set((draft.environment || '').match(/DOCKDOG_SECRET_[A-Z0-9_]+/g) || [])].map(marker => <label className="agent-secret-reentry" key={marker}>{marker.replace('DOCKDOG_SECRET_', '').toLowerCase().replaceAll('_', ' ')}<input type="password" autoComplete="new-password" placeholder="重新输入未保存在会话中的密码" value={secrets[marker] || ''} onChange={event => setSecrets(current => ({ ...current, [marker]: event.target.value }))}/></label>)}<button className="primary-button" onClick={reviewDraft}>审阅并部署 <ArrowUpRight size={15}/></button></> : <div className="agent-preview-empty">生成后的 Compose 配置会显示在这里。</div>}</aside>
    </div>
  </div>
}
