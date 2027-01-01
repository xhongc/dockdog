import { changeLanguage, language, languages, t } from './i18n.js'
import { lazy, StrictMode, Suspense, useEffect, useMemo, useRef, useState } from 'react'
import { createRoot } from 'react-dom/client'
import { Activity, AlertTriangle, ArrowDownToLine, ArrowLeft, ArrowRight, ArrowUpRight, Box, Check, CircleHelp, Clock3, Container, Copy, FileCode2, GripVertical, HardDrive, Image, Info, KeyRound, LayoutDashboard, Lightbulb, LockKeyhole, LogOut, Menu, Moon, Network, PanelLeftClose, PanelLeftOpen, Pencil, Play, Plus, RefreshCw, Search, Server, Settings2, Square, Star, Terminal, TerminalSquare, Trash2, UserRound, X, WandSparkles } from 'lucide-react'
import AgentPage from './AgentPage.jsx'
import { ConfirmProvider, useConfirm } from './ConfirmDialog.jsx'
import { composeImportName, importComposeBatch, isComposeYAML, readComposeFolder } from './composeImport.js'
import { launcherBackgroundFile } from './launcherBackground.js'
import { deploymentPublicationDraft } from './launcherPublication.js'
import dockdogLogo from './dockdog-logo.svg'
import './styles.css'

const ComposeTopology = lazy(() => import('./ComposeTopology.jsx'))

const templates = [
  { name: 'Nginx', image: 'nginx:alpine', description: t("轻量 Web 服务"), compose: 'services:\n  nginx:\n    image: nginx:alpine\n    ports:\n      - "8080:80"\n    volumes:\n      - /volume1/docker/nginx:/usr/share/nginx/html:ro' },
  { name: 'music_tag_web', image: 'xhongc/music_tag_web:latest', description: t("音乐标签编辑与曲库管理"), compose: 'services:\n  music_tag_web:\n    image: xhongc/music_tag_web:latest\n    ports:\n      - "8002:8002"\n    environment:\n      DJANGO_SECRET_KEY: "${DJANGO_SECRET_KEY:?请在 .env 中设置唯一密钥}"\n    volumes:\n      - /volume1/music:/app/media\n      - /volume1/docker/music_tag_web:/app/data\n    restart: unless-stopped' },
  { name: 'MariaDB', image: 'mariadb:11', description: t("关系型数据库"), compose: 'services:\n  mariadb:\n    image: mariadb:11\n    environment:\n      MARIADB_ROOT_PASSWORD: change-me\n    volumes:\n      - /volume1/docker/mariadb:/var/lib/mysql' },
]

const api = async (url, options) => { const response = await fetch(url, options); const data = await response.json(); if (!response.ok) throw new Error(data.error || t("请求失败")); return data }
const themeStorageKey = 'dockdog.theme'
const savedTheme = () => { try { return localStorage.getItem(themeStorageKey) === 'light' ? 'light' : 'dark' } catch { return 'dark' } }
const sidebarStorageKey = 'dockdog.sidebar'
const savedSidebarCollapsed = () => { try { return localStorage.getItem(sidebarStorageKey) === 'collapsed' } catch { return false } }

function LanguageSelect() {
  return <label className="language-select">
    <span>{t("语言")}</span>
    <select value={language} onChange={event => changeLanguage(event.target.value)}>
      {Object.entries(languages).map(([locale, label]) => <option key={locale} value={locale} lang={locale}>{label}</option>)}
    </select>
  </label>
}

function ThemeToggle({ theme, setTheme }) {
  const nextTheme = theme === 'dark' ? 'light' : 'dark'
  return <button type="button" className="icon-button theme-toggle" onClick={() => setTheme(nextTheme)} aria-label={t("切换到{0}主题", nextTheme === 'light' ? t("浅色") : t("暗色"))} title={t("切换到{0}主题", nextTheme === 'light' ? t("浅色") : t("暗色"))}>
    {theme === 'dark' ? <Lightbulb size={16}/> : <Moon size={16}/>}
  </button>
}

const pageViews = new Set(['launcher', 'settings', 'overview', 'templates', 'compose', 'images', 'volumes', 'networks', 'ports', 'registries', 'updates', 'deploy'])
const viewFromPath = () => {
  const view = location.pathname.replace(/^\//, '').replace(/\/$/, '')
  return pageViews.has(view) ? view : 'overview'
}

function App() {
  const confirmAction = useConfirm()
  const [containers, setContainers] = useState([]), [resourceStats, setResourceStats] = useState({}), [engineError, setEngineError] = useState(''), [loading, setLoading] = useState(true)
  const [theme, setTheme] = useState(savedTheme)
  const [sidebarCollapsed, setSidebarCollapsed] = useState(savedSidebarCollapsed)
  const [launcherDraft, setLauncherDraft] = useState(null)
  const [view, setCurrentView] = useState(viewFromPath), [query, setQuery] = useState(''), [containerFilter, setContainerFilter] = useState('running'), [compose, setCompose] = useState(null), [deployReturn, setDeployReturn] = useState('overview'), [agentOpen, setAgentOpen] = useState(false), [logs, setLogs] = useState(null), [terminal, setTerminal] = useState(null), [toast, setToast] = useState('')
  const [authRequired, setAuthRequired] = useState(true), [authenticated, setAuthenticated] = useState(false), [sessionReady, setSessionReady] = useState(false), [dockerVersion, setDockerVersion] = useState(''), [storage, setStorage] = useState(null), [containerDetails, setContainerDetails] = useState(null), [containerActionBusy, setContainerActionBusy] = useState(false)
  const load = async () => { try { const [data, resources] = await Promise.all([api('/api/summary'), api('/api/stats')]); setContainers(data.containers || []); setResourceStats(resources.stats || {}); setEngineError(data.error || '') } catch (error) { setEngineError(error.message) } finally { setLoading(false) } }
  const boot = async () => { try { const session = await api('/api/session'); setAuthRequired(session.required); setAuthenticated(session.authenticated); setSessionReady(true); if (!session.authenticated) return; const [system, disk] = await Promise.all([api('/api/system'), api('/api/storage')]); setDockerVersion(system.version || ''); setStorage(disk); await load() } catch (error) { setEngineError(error.message); setLoading(false); setSessionReady(true) } }
  const setView = next => {
    const path = `/${next}`
    if (location.pathname !== path) history.pushState({}, '', path)
    setCurrentView(next)
  }
  useEffect(() => { boot() }, [])
  useEffect(() => { document.documentElement.dataset.theme = theme; try { localStorage.setItem(themeStorageKey, theme) } catch {} }, [theme])
  useEffect(() => { try { localStorage.setItem(sidebarStorageKey, sidebarCollapsed ? 'collapsed' : 'expanded') } catch {} }, [sidebarCollapsed])
  useEffect(() => { const onPopState = () => setCurrentView(viewFromPath()); window.addEventListener('popstate', onPopState); return () => window.removeEventListener('popstate', onPopState) }, [])
  useEffect(() => { if (!authenticated) return undefined; const timer = setInterval(load, 15000); return () => clearInterval(timer) }, [authenticated])
  const running = containers.filter(item => item.state === 'running').length
  const filtered = useMemo(() => containers.filter(item => `${item.name} ${item.image} ${item.status}`.toLowerCase().includes(query.toLowerCase())), [containers, query])
  const act = async (id, action) => { try { await api(`/api/containers/${id}/${action}`, { method: 'POST' }); setToast(action === 'start' ? t("容器已启动") : action === 'stop' ? t("容器已停止") : t("容器已重启")); load() } catch (error) { setToast(error.message) } }
  const remove = async id => { if (!await confirmAction(t("删除容器不会删除挂载目录。确认继续？"))) return; try { await api(`/api/containers/${id}`, { method: 'DELETE' }); setToast(t("容器已删除，数据目录保留")); load() } catch (error) { setToast(error.message) } }
  const showLogs = async item => { setLogs({ name: item.name, body: t("读取日志中…") }); try { const data = await api(`/api/containers/${item.id}/logs`); setLogs({ name: item.name, body: data.logs || t("暂无日志") }) } catch (error) { setLogs({ name: item.name, body: error.message }) } }
  const showContainerDetails = async item => { try { setContainerDetails(await api(`/api/containers/${item.id}/details`)) } catch (error) { setToast(error.message) } }
  const operateContainer = async action => {
    if (action === 'kill' && !await confirmAction(t("强制终止容器 {0}？", containerDetails.name))) return
    setContainerActionBusy(true)
    try { await api(`/api/containers/${encodeURIComponent(containerDetails.id)}/${action}`, { method: 'POST' }); await load(); setContainerDetails(await api(`/api/containers/${encodeURIComponent(containerDetails.id)}/details`)) }
    catch (error) { setToast(error.message) } finally { setContainerActionBusy(false) }
  }
  const logout = async () => { try { await api('/api/logout', { method: 'POST' }) } finally { setAuthenticated(false); setAgentOpen(false); setView('overview') } }
  const openDeploy = initial => { setDeployReturn(view); setCompose(initial || { name: 'dockdog-app', yaml: templates[0].compose }); setView('deploy') }
  if (!sessionReady) return <div className="login-shell" role="status">{t("正在连接 Dockdog…")}</div>
  if (authRequired && !authenticated) return <Login onSuccess={() => { setAuthenticated(true); boot() }} />
  const openLauncher = draft => { setLauncherDraft(draft); setView('launcher'); load() }
  return <>{view === 'launcher' ? <AppLauncher initialDraft={launcherDraft} clearInitialDraft={() => setLauncherDraft(null)} openConsole={() => setView('overview')} theme={theme} setTheme={setTheme} />
    : <div className={`app-shell ${sidebarCollapsed ? 'sidebar-collapsed' : ''}`}>
    <Sidebar view={view} setView={setView} storage={storage} logout={logout} theme={theme} setTheme={setTheme} collapsed={sidebarCollapsed} onToggleCollapsed={() => setSidebarCollapsed(value => !value)} />
    <main className="content"><header className="topbar"><div className="mobile-brand"><img className="brand-mark brand-logo" src={dockdogLogo} alt=""/><strong>dockdog</strong></div><div className="crumb"><span className="muted">{t("本地 NAS")}</span><span>/</span><strong>{{overview:t("运行概览"),templates:t("应用模板"),compose:'Compose 项目',images:t("镜像"),volumes:t("数据卷"),networks:t("网络"),ports:t("端口管理"),registries:t("仓库凭据"),updates:t("自动化任务"),settings:t("设置"),deploy:t("部署应用")}[view]}</strong></div><div className="top-actions"><span className={`connection ${engineError ? 'offline' : ''}`}><i />{engineError ? t("Docker 未连接") : `Docker ${dockerVersion || t("已连接")}`}</span><ThemeToggle theme={theme} setTheme={setTheme}/><select className="mobile-view-select" aria-label={t("选择页面")} value={view === 'deploy' ? 'overview' : view} onChange={e => setView(e.target.value)}><option value="launcher">{t("应用导航")}</option><option value="overview">{t("容器")}</option><option value="templates">{t("应用模板")}</option><option value="compose">{t("Compose 项目")}</option><option value="images">{t("镜像")}</option><option value="volumes">{t("数据卷")}</option><option value="networks">{t("网络")}</option><option value="ports">{t("端口管理")}</option><option value="registries">{t("仓库")}</option><option value="updates">{t("自动化任务")}</option><option value="settings">{t("设置")}</option></select><details className="profile-menu"><summary aria-label={t("账户菜单")}><UserRound size={19}/></summary><div className="profile-dropdown"><button onClick={() => setView('settings')}><Settings2 size={16}/>{t("设置")}</button><button><CircleHelp size={16}/>{t("帮助文档")}</button></div></details></div></header>
      {view === 'overview' && <Overview containers={filtered} all={containers} running={running} filter={containerFilter} setFilter={setContainerFilter} stats={resourceStats} storage={storage} engineError={engineError} loading={loading} query={query} setQuery={setQuery} reload={load} act={act} remove={remove} showLogs={showLogs} openTerminal={item => setTerminal(item)} showDetails={showContainerDetails} openCompose={openDeploy} />}
      {view === 'templates' && <Templates onSelect={template => openDeploy({ name: template.id || template.name.toLowerCase(), yaml: template.compose, environment: template.environment, templateSource: template.source, templateExtras: template.extras })} />}
      {view === 'compose' && <ComposeInfo open={initial => openDeploy(initial)} openAgent={() => setAgentOpen(true)} containers={containers} />}
      {['images', 'volumes', 'networks'].includes(view) && <ResourcePage kind={view} />}
      {view === 'ports' && <PortsPage />}
      {view === 'registries' && <RegistryPage />}
      {view === 'updates' && <UpdatesPage />}
      {view === 'settings' && <SettingsPage />}
      {view === 'deploy' && <DeployPage initial={compose || { name: 'dockdog-app', yaml: templates[0].compose }} close={() => setView(deployReturn)} done={() => { setCompose(null); setView('compose'); setToast(t("应用已部署")); load() }} openLauncher={openLauncher} />}
    </main>
    {logs && <LogsModal logs={logs} close={() => setLogs(null)} />}
    {containerDetails && <Modal close={() => setContainerDetails(null)}><div className="modal-title"><div><p className="eyebrow">CONTAINER DETAILS</p><h2>{containerDetails.name}</h2></div><button className="icon-button" aria-label={t("关闭详情")} onClick={() => setContainerDetails(null)}><X size={17}/></button></div><div className="container-detail-actions">{containerDetails.status === 'running' ? <><button className="secondary-button" disabled={containerActionBusy} onClick={() => operateContainer('stop')}><Square size={14}/>{t("停止")}</button><button className="secondary-button" disabled={containerActionBusy} onClick={() => operateContainer('pause')}>{t("暂停")}</button></> : containerDetails.status === 'paused' ? <button className="secondary-button" disabled={containerActionBusy} onClick={() => operateContainer('unpause')}><Play size={14}/>{t("继续")}</button> : <button className="secondary-button" disabled={containerActionBusy} onClick={() => operateContainer('start')}><Play size={14}/>{t("启动")}</button>}<button className="secondary-button" disabled={containerActionBusy} onClick={() => operateContainer('restart')}><RefreshCw size={14}/>{t("重启")}</button><button className="secondary-button danger" disabled={containerActionBusy} onClick={() => operateContainer('kill')}>{t("强制终止")}</button></div><dl className="container-detail-grid"><div><dt>{t("镜像")}</dt><dd>{containerDetails.image}</dd></div><div><dt>{t("状态")}</dt><dd>{containerDetails.status}</dd></div><div><dt>{t("创建时间")}</dt><dd>{new Date(containerDetails.created).toLocaleString(language)}</dd></div><div><dt>{t("重启次数")}</dt><dd>{containerDetails.restartCount}</dd></div><div><dt>{t("重启策略")}</dt><dd>{containerDetails.restartPolicy || t("未设置")}</dd></div><div><dt>{t("Compose 项目")}</dt><dd>{containerDetails.labels?.['com.docker.compose.project'] || t("独立容器")}</dd></div></dl><section className="container-detail-section"><h3>{t("环境变量")}</h3>{containerDetails.environment?.length ? <div className="container-detail-list">{containerDetails.environment.map(value => <code key={value}>{value}</code>)}</div> : <p>{t("没有环境变量")}</p>}</section><section className="container-detail-section"><h3>{t("挂载")}</h3>{containerDetails.mounts?.length ? <div className="container-detail-list">{containerDetails.mounts.map((mount, index) => <code key={`${mount.Source}-${index}`}>{mount.Type}: {mount.Source} → {mount.Destination}{mount.RW === false ? t("（只读）") : ''}</code>)}</div> : <p>{t("没有挂载")}</p>}</section><section className="container-detail-section"><h3>{t("网络")}</h3><pre className="resource-detail-json">{JSON.stringify(containerDetails.networks, null, 2)}</pre></section></Modal>}
    {terminal && <TerminalModal container={terminal} close={() => setTerminal(null)} />}
    {toast && <div className="toast" onClick={() => setToast('')}><Activity size={16}/>{toast}<X size={15}/></div>}
    </div>}
    <AgentPage api={api} expanded={agentOpen} setExpanded={setAgentOpen} onLauncher={view === 'launcher'} onOpenSettings={() => { setAgentOpen(false); setView('settings') }} />
  </>
}

function Login({ onSuccess }) { const [password, setPassword] = useState(''), [error, setError] = useState(''), [saving, setSaving] = useState(false); const submit = async e => { e.preventDefault(); setSaving(true); setError(''); try { await api('/api/login', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ password }) }); onSuccess() } catch (e) { setError(e.message) } finally { setSaving(false) } }; return <div className="login-shell"><form className="login-card" onSubmit={submit}><img className="brand-mark brand-logo" src={dockdogLogo} alt=""/><p className="eyebrow">DOCKDOG / LOCAL NAS</p><h1>{t("欢迎回来。")}</h1><label>{t("管理员密码")}<div className="password-input"><LockKeyhole size={15}/><input type="password" autoFocus value={password} onChange={e => setPassword(e.target.value)} placeholder={t("输入密码")} /></div></label>{error && <div className="form-error">{error}</div>}<button className="primary-button" disabled={saving}>{saving ? t("验证中…") : t("进入控制台")} <ArrowUpRight size={15}/></button><LanguageSelect /></form></div> }

const launcherStorageKey = 'dockdog.launcher.apps.v1'
function LauncherIcon({ app, icons }) {
  const Icon = icons?.get(app.iconName) || Box
  return app.icon ? <img src={app.icon} alt=""/> : <Icon size={22} aria-hidden="true"/>
}

function LauncherIconPicker({ icons, error, selected, onSelect }) {
  const [query, setQuery] = useState('')
  const [limit, setLimit] = useState(72)
  const term = query.trim().toLowerCase().replace(/\s+/g, '-')
  const matches = icons ? [...icons].filter(([name]) => name.includes(term)) : []
  return <>
    <input type="search" aria-label={t("搜索 Lucide 图标")} placeholder={t("搜索图标名称")} value={query} onChange={event => { setQuery(event.target.value); setLimit(72) }}/>
    <div className="launcher-icon-options" role="group" aria-label={t("选择应用图标")}>
      {[['', Box], ...matches.slice(0, limit)].map(([name, Icon]) => <button type="button" key={name} className="icon-button" title={name || t("默认")} aria-label={name || t("默认")} aria-pressed={selected === name} onClick={() => onSelect(name)}><Icon size={18}/></button>)}
    </div>
    {!icons && <span role="status">{error || t("正在加载图标…")}</span>}
    {icons && !matches.length && <span role="status">{t("没有匹配的图标")}</span>}
    {matches.length > limit && <button type="button" className="launcher-action" onClick={() => setLimit(limit + 72)}>{t("显示更多")}</button>}
  </>
}
const launcherBackgroundKey = 'dockdog.launcher.background'
const launcherBlurKey = 'dockdog.launcher.blur'
const defaultLauncherGroup = '常用应用'
const webUrl = value => {
  try {
    const url = new URL(value)
    return ['http:', 'https:'].includes(url.protocol) ? url.href : null
  } catch { return null }
}
const savedLauncherState = () => {
  try {
    const stored = JSON.parse(localStorage.getItem(launcherStorageKey) || '{}')
    const apps = (Array.isArray(stored) ? stored : stored.apps || []).filter(app => app && typeof app.id === 'string' && typeof app.name === 'string' && typeof app.group === 'string' && webUrl(app.url) && (!app.icon || /^data:image\/(png|jpeg|webp);base64,/.test(app.icon)))
    const groups = [...new Set([...(Array.isArray(stored.groups) ? stored.groups : []), ...apps.map(app => app.group)].filter(group => typeof group === 'string' && group.trim()))]
    const imported = Array.isArray(stored.imported) ? stored.imported : []
    return { apps: apps.filter(app => !imported.includes(app.id) && !app.id.startsWith('published-')), groups: groups.length ? groups : [defaultLauncherGroup], favorites: Array.isArray(stored.favorites) ? stored.favorites : [] }
  } catch { return { apps: [], groups: [defaultLauncherGroup] } }
}

function AppLauncher({ openConsole, theme, setTheme, initialDraft, clearInitialDraft }) {
  const confirmAction = useConfirm()
  const [background, setBackground] = useState(() => {
    try { return localStorage.getItem(launcherBackgroundKey) || '' } catch { return '' }
  })
  const [backgroundFile, setBackgroundFile] = useState(null)
  const [blur, setBlur] = useState(() => Math.max(0, Math.min(32, Number(localStorage.getItem(launcherBlurKey)) || 0)))
  const [backgroundOpen, setBackgroundOpen] = useState(false)
  const [backgroundError, setBackgroundError] = useState('')
  const [backgroundBusy, setBackgroundBusy] = useState(false)
  const [saved, setSaved] = useState(savedLauncherState)
  const [published, setPublished] = useState([])
  const [publishing, setPublishing] = useState(false)
  const [editing, setEditing] = useState(false)
  const [search, setSearch] = useState('')
  const [activeGroup, setActiveGroup] = useState('')
  const [draft, setDraft] = useState(() => initialDraft && { ...initialDraft, group: saved.groups[0] })
  const [icons, setIcons] = useState(null)
  const [iconsError, setIconsError] = useState('')
  const [groupDraft, setGroupDraft] = useState(null)
  const [renamingGroup, setRenamingGroup] = useState(null)
  const [error, setError] = useState('')
  const searchInput = useRef(null)
  useEffect(() => {
    let active = true
    launcherBackgroundFile().then(file => { if (active && file) setBackgroundFile(current => current || file) }).catch(() => {})
    return () => { active = false }
  }, [])
  useEffect(() => {
    if (!backgroundFile) return
    const url = URL.createObjectURL(backgroundFile)
    setBackground(url)
    return () => URL.revokeObjectURL(url)
  }, [backgroundFile])
  const saveBackground = async file => {
    try {
      await launcherBackgroundFile(file)
      try { localStorage.removeItem(launcherBackgroundKey) } catch {}
      setBackgroundFile(file)
      if (!file) setBackground('')
      setBackgroundError('')
    } catch {
      setBackgroundError(t("浏览器存储空间不足，背景未保存。"))
    }
  }
  const uploadBackground = async event => {
    const file = event.target.files?.[0]
    event.target.value = ''
    if (!file) return
    if (!['image/png', 'image/jpeg', 'image/webp'].includes(file.type) || file.size > 50 * 1024 * 1024) {
      setBackgroundError(t("请选择 50 MB 以内的 PNG、JPG 或 WebP 图片。"))
      return
    }
    setBackgroundBusy(true)
    const url = URL.createObjectURL(file)
    try {
      const image = new window.Image()
      image.src = url
      await image.decode()
      await saveBackground(file)
    } catch {
      setBackgroundError(t("无法读取这张背景图片。"))
    } finally {
      URL.revokeObjectURL(url)
      setBackgroundBusy(false)
    }
  }
  useEffect(() => { clearInitialDraft() }, [])
  useEffect(() => {
    const focusSearch = event => {
      if (event.key !== '/' || event.isComposing || event.altKey || event.ctrlKey || event.metaKey ||
        backgroundOpen || draft || groupDraft !== null || event.target.closest?.('input, textarea, select, [contenteditable]')) return
      event.preventDefault()
      searchInput.current?.focus()
    }
    window.addEventListener('keydown', focusSearch)
    return () => window.removeEventListener('keydown', focusSearch)
  }, [backgroundOpen, draft, groupDraft])
  useEffect(() => {
    let cancelled = false
    api('/api/launcher/publications').then(({ apps }) => {
      if (!cancelled) setPublished(current => [...apps.filter(app => !current.some(item => item.id === app.id)), ...current])
    }).catch(error => { if (!cancelled) setError(error.message) })
    return () => { cancelled = true }
  }, [])
  const sharedGroups = new Set(published.map(app => app.group))
  const groups = [...new Set([...saved.groups, ...sharedGroups])]
  const apps = [...saved.apps, ...published]
  const needsIcons = Boolean(draft || apps.some(app => app.iconName))
  useEffect(() => {
    if (!needsIcons || icons) return
    let cancelled = false
    import('./launcherIcons.js').then(({ default: catalog }) => {
      if (!cancelled) setIcons(catalog)
    }).catch(() => {
      if (!cancelled) setIconsError(t("无法加载 Lucide 图标目录"))
    })
    return () => { cancelled = true }
  }, [needsIcons, icons])
  const query = search.trim().toLowerCase()
  const visibleApps = apps.filter(app => `${app.name} ${app.url}`.toLowerCase().includes(query))
  const favorites = saved.favorites || []
  const pinnedApps = favorites.map(id => visibleApps.find(app => app.id === id)).filter(Boolean)
  const saveState = (nextApps, nextGroups = saved.groups, nextFavorites = favorites) => {
    try {
      const next = { ...saved, apps: nextApps, groups: nextGroups, favorites: nextFavorites }
      localStorage.setItem(launcherStorageKey, JSON.stringify(next))
      setSaved(next)
      setError('')
      return true
    } catch {
      setError(t("保存失败，请检查浏览器存储空间。"))
      return false
    }
  }
  const toggleFavorite = id => saveState(saved.apps, saved.groups, favorites.includes(id) ? favorites.filter(item => item !== id) : [...favorites, id])
  const moveFavorite = (id, direction) => {
    const index = favorites.indexOf(id)
    const neighbor = pinnedApps[pinnedApps.findIndex(app => app.id === id) + direction]
    if (!neighbor) return
    const next = [...favorites]
    const target = next.indexOf(neighbor.id)
    ;[next[index], next[target]] = [next[target], next[index]]
    saveState(saved.apps, saved.groups, next)
  }
  const changePublication = async (id, changes) => {
    try {
      const result = await api(`/api/launcher/publications/${encodeURIComponent(id)}`, changes
        ? { method: 'PATCH', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(changes) }
        : { method: 'DELETE' })
      setPublished(current => changes ? current.map(app => app.id === id ? result.after : app) : current.filter(app => app.id !== id))
      setError('')
      return true
    } catch (failure) {
      setError(failure.message)
      return false
    }
  }
  const saveDraft = async event => {
    event.preventDefault()
    const url = webUrl(draft.url)
    if (!url) { setError(t("请输入以 http:// 或 https:// 开头的地址。")); return }
    const next = { id: draft.id || `${Date.now()}-${Math.random().toString(36).slice(2)}`, name: draft.name.trim(), group: draft.group, url, icon: draft.icon || '' }
    next.iconName = draft.iconName || ''
    if (!next.name || !groups.includes(next.group)) { setError(t("请填写应用名称并选择分组。")); return }
    if (draft.publish) {
      if (publishing) return
      setPublishing(true)
      try {
        const publishedApp = await api('/api/launcher/publications', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ name: next.name, url: next.url, group: next.group, iconName: next.iconName }),
        })
        setPublished(current => [...current.filter(app => app.id !== publishedApp.id), publishedApp])
        setError('')
        setDraft(null)
      } catch (failure) {
        setError(failure.message)
      } finally { setPublishing(false) }
      return
    }
    if (draft.id?.startsWith('published-')) {
      if (await changePublication(draft.id, { name: next.name, url: next.url, group: next.group, iconName: next.iconName })) setDraft(null)
      return
    }
    if (saveState(draft.id ? saved.apps.map(app => app.id === draft.id ? next : app) : [...saved.apps, next], [...new Set([...saved.groups, next.group])])) setDraft(null)
  }
  const addGroup = event => {
    event.preventDefault()
    const name = groupDraft.trim()
    if (!name) { setError(t("请输入分组名称。")); return }
    if (groups.some(group => group !== renamingGroup && group.toLowerCase() === name.toLowerCase())) { setError(t("这个分组已经存在。")); return }
    const nextGroups = renamingGroup ? saved.groups.map(group => group === renamingGroup ? name : group) : [...saved.groups, name]
    const nextApps = renamingGroup ? saved.apps.map(app => app.group === renamingGroup ? { ...app, group: name } : app) : saved.apps
    if (saveState(nextApps, nextGroups)) { setGroupDraft(null); setRenamingGroup(null) }
  }
  const deleteGroup = async group => {
    const target = saved.groups.find(item => item !== group && item === defaultLauncherGroup) || saved.groups.find(item => item !== group) || (group === defaultLauncherGroup ? '其他应用' : defaultLauncherGroup)
    const count = saved.apps.filter(app => app.group === group).length
    if (!await confirmAction(t("删除“{0}”分组？{1}", group, count ? t("其中 {0} 个应用将移至“{1}”。", count, target) : ''))) return
    saveState(saved.apps.map(app => app.group === group ? { ...app, group: target } : app), [...saved.groups.filter(item => item !== group), ...(saved.groups.length === 1 ? [target] : [])])
  }
  const moveToGroup = (id, group) => id.startsWith('published-')
    ? changePublication(id, { group })
    : saveState(saved.apps.map(app => app.id === id ? { ...app, group } : app), [...new Set([...saved.groups, group])])
  const removeApp = async id => {
    if (!await confirmAction(t("移除此应用入口？"))) return
    if (id.startsWith('published-')) changePublication(id)
    else saveState(saved.apps.filter(app => app.id !== id))
  }
  const uploadIcon = event => {
    const file = event.target.files?.[0]
    if (!file) return
    if (!['image/png', 'image/jpeg', 'image/webp'].includes(file.type) || file.size > 256 * 1024) {
      setError(t("请上传 256 KB 以内的 PNG、JPG 或 WebP 图片。"))
      event.target.value = ''
      return
    }
    const reader = new FileReader()
    reader.onload = () => { setDraft(current => current === draft ? { ...current, icon: reader.result, iconName: '' } : current); setError('') }
    reader.onerror = () => setError(t("无法读取这个图标文件。"))
    reader.readAsDataURL(file)
  }
  useEffect(() => {
    if (!draft) return undefined
    const onKeyDown = event => { if (event.key === 'Escape') setDraft(null) }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [draft])
  return <main className={`launcher${background ? ' has-background' : ''}`}>
    {background && <div className="launcher-wallpaper" aria-hidden="true"><img src={background} alt="" style={{ filter: `blur(${blur}px)` }}/></div>}
    <header className="launcher-header" id="launcher-header" popover="auto">
      <div className="launcher-brand"><img className="brand-mark brand-logo" src={dockdogLogo} alt=""/><strong>dockdog</strong></div>
      <div className="launcher-actions">
        <ThemeToggle theme={theme} setTheme={setTheme}/>
        <LanguageSelect />
        <button type="button" className="launcher-action" popoverTarget="launcher-header" popoverTargetAction="hide" onClick={() => { setBackgroundError(''); setBackgroundOpen(true) }}><Image size={16}/>{t("背景")}</button>
        {editing && <><button type="button" className="launcher-action" popoverTarget="launcher-header" popoverTargetAction="hide" onClick={() => { setDraft({ name: '', url: '', group: groups[0], icon: '' }); setError('') }}><Plus size={16}/>{t("添加应用")}</button><button type="button" className="launcher-action" popoverTarget="launcher-header" popoverTargetAction="hide" onClick={() => { setGroupDraft(''); setError('') }}><Plus size={16}/>{t("添加分组")}</button></>}
        <button type="button" className={`launcher-action ${editing ? 'is-active' : ''}`} onClick={() => { setEditing(!editing); setDraft(null); setGroupDraft(null); setError('') }} aria-pressed={editing}><Pencil size={16}/>{editing ? t("完成") : t("编辑")}</button>
        <button type="button" className="launcher-action launcher-console" onClick={openConsole}><LayoutDashboard size={16}/>{t("控制台")} <ArrowUpRight size={15}/></button>
      </div>
    </header>
    <div className="launcher-body">
      <section className="launcher-intro">
        <div className="launcher-brand"><img className="brand-mark brand-logo" src={dockdogLogo} alt="Dockdog"/><h1>{t("应用导航")}</h1></div>
        <button type="button" className="icon-button" popoverTarget="launcher-header" aria-label={t("应用导航菜单")} title={t("应用导航菜单")}><Menu size={16}/></button>
      </section>
      <div className="launcher-tools">
        <div className="launcher-search"><Search size={17}/><input ref={searchInput} type="search" aria-label={t("搜索应用")} placeholder={t("搜索应用或地址")} value={search} onChange={event => setSearch(event.target.value)} onKeyDown={event => {
          if (event.nativeEvent.isComposing) return
          if (event.key === 'Escape') { setSearch(''); event.currentTarget.blur() }
          if (event.key === 'Enter' && query && visibleApps.length && !editing) window.open((pinnedApps[0] || visibleApps[0]).url, '_blank', 'noopener,noreferrer')
        }}/>{search && <button type="button" aria-label={t("清除搜索")} onClick={() => { setSearch(''); searchInput.current?.focus() }}><X size={15}/></button>}</div>
        <div className="launcher-group-nav" aria-label={t("应用分组")}>{groups.map(group => <button type="button" className={activeGroup === group ? 'active' : ''} key={group} onClick={() => { setActiveGroup(group); document.getElementById(`launcher-group-${groups.indexOf(group)}`)?.scrollIntoView({ behavior: 'smooth', block: 'start' }) }}>{group}<span>{apps.filter(app => app.group === group).length}</span></button>)}</div>
      </div>
      {pinnedApps.length > 0 && <section className="launcher-group" aria-label={t("收藏")}>
        <div className="launcher-group-head"><div><h2>{t("收藏")}</h2></div></div>
        <div className="launcher-grid">{pinnedApps.map((app, index) => <article className="launcher-card launcher-favorite" key={app.id}>
          <a href={app.url} target="_blank" rel="noopener noreferrer"><span className="launcher-card-icon"><LauncherIcon app={app} icons={icons}/></span><strong>{app.name}</strong><small>{new URL(app.url).host}</small></a>
          {editing && <div className="launcher-favorite-order">
            <button type="button" aria-label={t("前移 {0}", app.name)} title={t("前移")} disabled={!index} onClick={() => moveFavorite(app.id, -1)}><ArrowLeft size={14}/></button>
            <button type="button" aria-label={t("后移 {0}", app.name)} title={t("后移")} disabled={index === pinnedApps.length - 1} onClick={() => moveFavorite(app.id, 1)}><ArrowRight size={14}/></button>
          </div>}
        </article>)}</div>
      </section>}
      {error && !draft && <p className="launcher-error" role="alert">{error}</p>}
      {groupDraft !== null && <form className="launcher-group-form" onSubmit={addGroup}><label>{t("分组名称")}<input autoFocus maxLength="40" value={groupDraft} onChange={event => setGroupDraft(event.target.value)} placeholder={t("例如影音娱乐")}/></label><button type="submit" className="launcher-action launcher-console">{renamingGroup ? t("保存名称") : t("创建分组")}</button><button type="button" className="launcher-action" onClick={() => { setGroupDraft(null); setRenamingGroup(null) }}>{t("取消")}</button></form>}
      {groups.map((group, groupIndex) => {
        const items = visibleApps.filter(app => app.group === group)
        if (!items.length && search) return null
        return <section id={`launcher-group-${groupIndex}`} className="launcher-group" aria-label={group} key={group} onDragOver={event => { if (editing) event.preventDefault() }} onDrop={event => { event.preventDefault(); if (editing) moveToGroup(event.dataTransfer.getData('text/plain'), group) }}>
          <div className="launcher-group-head"><div><h2>{group}</h2></div><div className="launcher-group-meta"><span>{items.length} {t("个应用")}</span>{editing && saved.groups.includes(group) && <><button type="button" className="launcher-group-tool" aria-label={t("重命名分组 {0}", group)} title={t("重命名分组")} onClick={() => { setGroupDraft(group); setRenamingGroup(group); setError('') }}><Pencil size={14}/></button><button type="button" className="launcher-group-tool" aria-label={t("删除分组 {0}", group)} title={t("删除分组")} onClick={() => deleteGroup(group)}><Trash2 size={14}/></button></>}</div></div>
          {items.length ? <div className="launcher-grid">{items.map(app => <article className={`launcher-card ${editing ? 'is-editing' : ''}`} key={app.id} draggable={editing} onDragStart={event => { event.dataTransfer.setData('text/plain', app.id); event.dataTransfer.effectAllowed = 'move' }}>
            <a href={app.url} target="_blank" rel="noopener noreferrer" aria-label={t("打开 {0}", app.name)} onClick={event => { if (editing) event.preventDefault() }}>
              <span className="launcher-card-icon"><LauncherIcon app={app} icons={icons}/></span><strong>{app.name}</strong><small>{new URL(app.url).host}</small><ArrowUpRight className="launcher-card-arrow" size={17}/>
            </a>
            <button type="button" className="launcher-star" title={favorites.includes(app.id) ? t("取消收藏") : t("收藏")} aria-label={t("收藏 {0}", app.name)} aria-pressed={favorites.includes(app.id)} onClick={() => toggleFavorite(app.id)}><Star size={15}/></button>
            {editing && <><span className="launcher-drag-handle" title={t("拖动到其他分组")} aria-hidden="true"><GripVertical size={16}/></span><div className="launcher-card-tools"><label className="sr-only" htmlFor={`group-${app.id}`}>{t("移动")} {app.name} {t("到分组")}</label><select id={`group-${app.id}`} aria-label={t("移动 {0} 到分组", app.name)} value={app.group} onChange={event => moveToGroup(app.id, event.target.value)}>{groups.map(option => <option key={option}>{option}</option>)}</select><button type="button" onClick={() => { setDraft(app); setError('') }} aria-label={t("编辑 {0}", app.name)}><Pencil size={14}/></button><button type="button" onClick={() => removeApp(app.id)} aria-label={t("移除 {0}", app.name)}><Trash2 size={14}/></button></div></>}
          </article>)}</div> : <div className="launcher-dropzone">{t("暂无应用")}</div>}
        </section>
      })}
      {!visibleApps.length && <div className="launcher-empty-state"><Search size={20}/><strong>{search ? t("没有匹配的应用") : t("还没有应用入口")}</strong><span>{search ? t("试试应用名称或地址中的其他关键词。") : t("添加常用服务地址，集中管理你的 NAS 应用。")}</span>{!search && <button type="button" className="launcher-action launcher-console" onClick={() => { setEditing(true); setDraft({ name: '', url: '', group: groups[0], icon: '' }) }}><Plus size={15}/>{t("添加第一个应用")}</button>}</div>}
    </div>
    {backgroundOpen && <dialog className="launcher-dialog launcher-background-dialog" ref={element => {
      if (element && !element.open) element.showModal()
    }} onClose={() => setBackgroundOpen(false)} aria-labelledby="launcher-background-title">
      <div className="launcher-dialog-head"><h2 id="launcher-background-title">{t("应用导航背景")}</h2><form method="dialog"><button type="submit" aria-label={t("关闭")}><X size={18}/></button></form></div>
      <label className="launcher-upload">{t("上传图片")}<input type="file" accept="image/png,image/jpeg,image/webp" disabled={backgroundBusy} onChange={uploadBackground}/></label>
      <label>{t("背景虚化")} <output>{blur} px</output><input type="range" min="0" max="32" value={blur} disabled={!background} onChange={event => {
        const value = Number(event.target.value)
        setBlur(value)
        try { localStorage.setItem(launcherBlurKey, String(value)) }
        catch { setBackgroundError(t("虚化已应用，浏览器未能保存设置。")) }
      }}/></label>
      {backgroundError && <p className="launcher-error" role="alert">{backgroundError}</p>}
      <div className="launcher-dialog-actions"><button type="button" className="launcher-action" disabled={!background || backgroundBusy} onClick={() => saveBackground(null)}>{t("恢复默认背景")}</button></div>
    </dialog>}
    {draft && <div className="launcher-overlay" onMouseDown={event => { if (event.target === event.currentTarget) setDraft(null) }}><form className="launcher-dialog" onSubmit={saveDraft} role="dialog" aria-modal="true" aria-labelledby="launcher-dialog-title">
      <div className="launcher-dialog-head"><h2 id="launcher-dialog-title">{draft.publish ? t("发布到应用导航") : draft.id ? t("编辑应用") : t("添加应用")}</h2><button type="button" onClick={() => setDraft(null)} aria-label={t("关闭")}><X size={18}/></button></div>
      <label>{t("应用名称")}<input autoFocus required maxLength="60" value={draft.name} onChange={event => setDraft({ ...draft, name: event.target.value })} placeholder={t("例如 music_tag_web")}/></label>
      <label>{t("访问地址")}<input type="url" required list={draft.addresses?.length ? "launcher-address-suggestions" : undefined} value={draft.url} onChange={event => setDraft({ ...draft, url: event.target.value })} placeholder="http://nas.local:8096"/></label>
      {draft.addresses?.length > 0 && <datalist id="launcher-address-suggestions">{draft.addresses.map(address => <option key={address} value={address}/>)}</datalist>}
      <label>{t("分组")}<select required value={draft.group} onChange={event => setDraft({ ...draft, group: event.target.value })}>{groups.map(group => <option key={group}>{group}</option>)}</select></label>
      <div className="launcher-icon-field">
        <span>{t("应用图标")}</span>
        <LauncherIconPicker icons={icons} error={iconsError} selected={draft.icon ? null : draft.iconName || ''} onSelect={iconName => setDraft({ ...draft, icon: '', iconName })}/>
        {!draft.publish && !draft.id?.startsWith('published-') && <div>
          {draft.icon && <img src={draft.icon} alt={t("自定义图标预览")}/>}
          <label className="launcher-upload">{t("上传图标")}<input type="file" accept="image/png,image/jpeg,image/webp" onChange={uploadIcon}/></label>
        </div>}
      </div>
      {error && <div className="launcher-error" role="alert">{error}</div>}
      <div className="launcher-dialog-actions"><button type="button" className="launcher-action" onClick={() => setDraft(null)}>{t("取消")}</button><button type="submit" className="launcher-action launcher-console" disabled={publishing}>{draft.publish ? t("发布") : t("保存应用")}</button></div>
    </form></div>}
  </main>
}

function Sidebar({ view, setView, storage, logout, theme, setTheme, collapsed, onToggleCollapsed }) {
  const used = storage?.usedPercent || 0
  const toggleLabel = collapsed ? t("展开侧边栏") : t("收起侧边栏")
  const storageTitle = storage?.error ? t("未接入") : storage ? `${t("存储空间")} ${used.toFixed(0)}%` : t("存储空间")
  return <aside className={`sidebar ${collapsed ? 'collapsed' : ''}`}>
    <div className="brand">
      <img className="brand-mark brand-logo" src={dockdogLogo} alt=""/>
      <div className="brand-text"><strong>dockdog</strong><small>{t("NAS Docker 控制台")}</small></div>
      <button type="button" className="sidebar-toggle" onClick={onToggleCollapsed} aria-label={toggleLabel} title={toggleLabel} aria-expanded={!collapsed}>
        {collapsed ? <PanelLeftOpen size={16}/> : <PanelLeftClose size={16}/>}
      </button>
    </div>
    <nav>
      <span className="nav-label">{t("工作区")}</span>
      <NavItem icon={<LayoutDashboard size={17}/>} label={t("容器")} active={view === 'overview'} onClick={() => setView('overview')} />
      <NavItem icon={<Box size={17}/>} label={t("应用模板")} active={view === 'templates'} onClick={() => setView('templates')} />
      <NavItem icon={<Box size={17}/>} label={t("应用导航")} active={false} onClick={() => setView('launcher')} />
      <span className="nav-label nav-label-spaced">{t("资源")}</span>
      <NavItem icon={<FileCode2 size={17}/>} label={t("Compose 项目")} active={view === 'compose'} onClick={() => setView('compose')} />
      <NavItem icon={<Image size={17}/>} label={t("镜像")} active={view === 'images'} onClick={() => setView('images')} />
      <NavItem icon={<KeyRound size={17}/>} label={t("仓库凭据")} active={view === 'registries'} onClick={() => setView('registries')} />
      <NavItem icon={<HardDrive size={17}/>} label={t("数据卷")} active={view === 'volumes'} onClick={() => setView('volumes')} />
      <NavItem icon={<Network size={17}/>} label={t("网络")} active={view === 'networks'} onClick={() => setView('networks')} />
      <NavItem icon={<Server size={17}/>} label={t("端口管理")} active={view === 'ports'} onClick={() => setView('ports')} />
      <span className="nav-label nav-label-spaced">{t("运维")}</span>
      <NavItem icon={<WandSparkles size={17}/>} label={t("自动化任务")} active={view === 'updates'} onClick={() => setView('updates')} />
      <NavItem icon={<Settings2 size={17}/>} label={t("设置")} active={view === 'settings'} onClick={() => setView('settings')} />
    </nav>
    <div className="sidebar-bottom">
      <div className="storage-card" title={storageTitle}>
        <div className="storage-row"><span><HardDrive size={15}/> {t("存储空间")}</span><span className={storage && !storage.writable ? 'warning-text' : 'muted'}>{storage?.error ? t("未接入") : storage ? `${used.toFixed(0)}%` : t("读取中")}</span></div>
        <div className="storage-track"><span style={{ width: `${Math.min(100, used)}%` }} /></div>
        <small>{storage?.writable === false ? t("数据目录不可写") : storage?.path || t("连接 NAS 数据目录后显示使用情况")}</small>
      </div>
      <ThemeToggle theme={theme} setTheme={setTheme}/>
      <button className="sidebar-link" onClick={logout} title={t("退出登录")} aria-label={t("退出登录")}><LogOut size={16}/> <span>{t("退出登录")}</span></button>
    </div>
  </aside>
}
function NavItem({ icon, label, active, onClick }) { return <button className={`nav-item ${active ? 'active' : ''}`} onClick={onClick} title={label} aria-label={label} aria-current={active ? 'page' : undefined}>{icon}<span>{label}</span>{active && <i />}</button> }

function SettingsPage() {
  const [data, setData] = useState(null), [hours, setHours] = useState(24), [error, setError] = useState(''), [message, setMessage] = useState(''), [busy, setBusy] = useState(false)
  const [password, setPassword] = useState({ current: '', next: '' }), [notification, setNotification] = useState({ webhookUrl: '', success: false, failure: true, clear: false }), [thresholds, setThresholds] = useState({ cpuPercent: 90, memoryPercent: 90 }), [aiSettings, setAISettings] = useState({ model: '', baseUrl: '', yolo: false, apiKey: '', clearApiKey: false, apiKeyConfigured: false, apiKeySource: 'none' })
  const load = async () => {
    setError('')
    try {
      const [sessions, audit, notifications, monitoring, history, ai] = await Promise.all([
        api('/api/security/sessions'), api('/api/security/audit'), api('/api/notifications'),
        api('/api/monitoring/settings'), api(`/api/monitoring/history?hours=${hours}`), api('/api/ai/settings'),
      ])
      setData({ sessions: sessions.sessions || [], events: audit.events || [], notifications, history: history.history || {} })
      setNotification(current => ({ ...current, success: notifications.success, failure: notifications.failure, clear: false }))
      setThresholds({ cpuPercent: monitoring.cpuPercent, memoryPercent: monitoring.memoryPercent })
      setAISettings({ model: ai.model, baseUrl: ai.baseUrl, yolo: ai.yolo, apiKey: '', clearApiKey: false, apiKeyConfigured: Boolean(ai.apiKeyConfigured), apiKeySource: ai.apiKeySource || 'none' })
    } catch (e) { setError(e.message) }
  }
  useEffect(() => { load() }, [hours])
  const submit = async (event, action) => {
    event.preventDefault(); setBusy(true); setError(''); setMessage('')
    try { await action(); await load() } catch (e) { setError(e.message) } finally { setBusy(false) }
  }
  const revoke = async id => { setBusy(true); setError(''); try { await api(`/api/security/sessions/${encodeURIComponent(id)}`, { method: 'DELETE' }); await load() } catch (e) { setError(e.message) } finally { setBusy(false) } }
  const revokeOthers = async () => { setBusy(true); setError(''); try { const result = await api('/api/security/sessions/revoke-others', { method: 'POST' }); setMessage(t("已撤销 {0} 个会话", result.revoked)); await load() } catch (e) { setError(e.message) } finally { setBusy(false) } }
  const sendTest = async () => { setBusy(true); setError(''); try { await api('/api/notifications/test', { method: 'POST' }); setMessage(t("测试通知已发送")) } catch (e) { setError(e.message) } finally { setBusy(false) } }
  const sample = async () => { setBusy(true); setError(''); try { await api('/api/monitoring/sample', { method: 'POST' }); await load(); setMessage(t("已更新监控数据")) } catch (e) { setError(e.message) } finally { setBusy(false) } }
  return <div className="page settings-page">
    <LanguageSelect />
    <section className="section-heading"><div><p className="eyebrow">ADMINISTRATION</p><h1>{t("设置")}</h1><p>{t("管理 Agent、登录安全、通知和容器资源阈值。")}</p></div><button className="icon-button" onClick={load} aria-label={t("刷新设置")}><RefreshCw size={16}/></button></section>
    {error && <div className="resource-message error" role="alert">{error}</div>}{message && <div className="resource-message" role="status">{message}</div>}
    <section className="settings-section"><div className="settings-section-heading"><div><h2>{t("Agent 模型")}</h2><p>{t("配置 OpenAI 兼容模型。API Key 可在此填写并保存在服务端，也可使用环境变量 DOCKDOG_AI_API_KEY。")}</p></div></div><form className="settings-form" onSubmit={event => submit(event, async () => { const { apiKeyConfigured, apiKeySource, ...payload } = aiSettings; await api('/api/ai/settings', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ ...payload, apiKey: payload.clearApiKey ? '' : payload.apiKey }) }); setMessage(t("Agent 模型设置已保存")) })}><label>{t("模型名称")}<input required maxLength="200" value={aiSettings.model} onChange={event => setAISettings({ ...aiSettings, model: event.target.value })} placeholder={t("例如 gpt-4o-mini")} autoComplete="off"/></label><label>{t("API 地址")}<input required type="url" maxLength="2048" value={aiSettings.baseUrl} onChange={event => setAISettings({ ...aiSettings, baseUrl: event.target.value })} placeholder="https://api.openai.com/v1" autoComplete="url"/></label><label>{t("API Key")}<input type="password" maxLength="512" value={aiSettings.apiKey} disabled={aiSettings.clearApiKey} onChange={event => setAISettings({ ...aiSettings, apiKey: event.target.value, clearApiKey: false })} placeholder={aiSettings.clearApiKey ? t("保存后将清除") : aiSettings.apiKeyConfigured ? (aiSettings.apiKeySource === 'stored' ? t("已保存，留空保持不变") : t("已由环境变量提供，填写可覆盖")) : 'sk-...'} autoComplete="new-password" spellCheck={false}/></label>{aiSettings.apiKeySource === 'stored' && <label className="settings-check settings-wide"><input type="checkbox" checked={aiSettings.clearApiKey} onChange={event => setAISettings({ ...aiSettings, clearApiKey: event.target.checked, apiKey: '' })}/>{t("清除已保存的 API Key（回退到环境变量）")}</label>}<label className="settings-check settings-wide"><input type="checkbox" checked={Boolean(aiSettings.yolo)} onChange={event => setAISettings({ ...aiSettings, yolo: event.target.checked })}/>{t("开启 YOLO 模式（高风险操作自动执行，无需逐项审批）")}</label><p className="settings-yolo-note settings-wide" role="note"><AlertTriangle size={14}/><span>{t("开启后，Agent 对部署、删除、停止、重启和修改自动化任务等高风险操作只生成预览并自动执行，不再暂停等待逐项审批；仍需你填写新密钥时会暂停。请仅在可信环境使用。")}</span></p><button className="primary-button" disabled={busy}>{t("保存模型设置")}</button></form></section>
    <section className="settings-section"><div className="settings-section-heading"><div><h2>{t("管理员密码")}</h2><p>{t("新密码至少 12 个字符，修改后其他会话会退出。")}</p></div></div><form className="settings-form settings-password" onSubmit={event => submit(event, async () => { await api('/api/security/password', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ current: password.current, new: password.next }) }); setPassword({ current: '', next: '' }); setMessage(t("管理员密码已更新")) })}><label>{t("当前密码")}<input required type="password" autoComplete="current-password" value={password.current} onChange={e => setPassword({ ...password, current: e.target.value })}/></label><label>{t("新密码")}<input required type="password" minLength="12" maxLength="1024" autoComplete="new-password" value={password.next} onChange={e => setPassword({ ...password, next: e.target.value })}/></label><button className="secondary-button" disabled={busy}>{t("更新密码")}</button></form></section>
    <section className="settings-section"><div className="settings-section-heading"><div><h2>{t("登录会话")}</h2><p>{t("查看活跃会话并撤销不再使用的设备。")}</p></div><button className="secondary-button" disabled={busy || !data?.sessions.some(item => !item.current)} onClick={revokeOthers}>{t("撤销其他会话")}</button></div><div className="settings-table-wrap"><table role="table" className="responsive-table"><thead role="rowgroup"><tr role="row"><th role="columnheader">{t("设备")}</th><th role="columnheader">{t("登录时间")}</th><th role="columnheader">{t("到期时间")}</th><th role="columnheader">{t("状态")}</th><th/></tr></thead><tbody role="rowgroup">{data?.sessions.map(item => <tr role="row" key={item.id}><td role="cell" data-table-wide="">{item.userAgent || t("未知设备")}<small>{item.remoteAddr}</small></td><td role="cell" data-label={t("登录时间")}>{new Date(item.createdAt).toLocaleString(language)}</td><td role="cell" data-label={t("到期时间")}>{new Date(item.expiresAt).toLocaleString(language)}</td><td role="cell" data-label={t("状态")}>{item.current ? t("当前会话") : t("活跃")}</td><td role="cell" data-table-wide="">{!item.current && <button className="icon-button" aria-label={t("撤销此会话")} disabled={busy} onClick={() => revoke(item.id)}><Trash2 size={14}/></button>}</td></tr>)}{data && !data.sessions.length && <tr role="row"><td role="cell" data-table-wide="" colSpan="5">{t("没有活跃会话")}</td></tr>}</tbody></table></div></section>
    <section className="settings-section"><div className="settings-section-heading"><div><h2>{t("Webhook 通知")}</h2><p>{data?.notifications.configured ? t("已配置通知地址。保存时留空可保留现有地址。") : t("为自动化任务和资源告警配置通知地址。")}</p></div></div><form className="settings-form settings-notifications" onSubmit={event => submit(event, async () => { await api('/api/notifications', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(notification) }); setMessage(t("通知设置已保存")) })}><label className="settings-wide">{t("Webhook 地址")}<input type="url" maxLength="2048" value={notification.webhookUrl} onChange={e => setNotification({ ...notification, webhookUrl: e.target.value, clear: false })} placeholder={data?.notifications.configured ? t("已配置，留空以保留") : 'https://example.com/webhook'}/></label><label className="settings-check"><input type="checkbox" checked={notification.success} onChange={e => setNotification({ ...notification, success: e.target.checked })}/>{t("任务成功")}</label><label className="settings-check"><input type="checkbox" checked={notification.failure} onChange={e => setNotification({ ...notification, failure: e.target.checked })}/>{t("任务失败与告警")}</label>{data?.notifications.configured && <label className="settings-check"><input type="checkbox" checked={notification.clear} onChange={e => setNotification({ ...notification, clear: e.target.checked, webhookUrl: '' })}/>{t("清除已保存地址")}</label>}<div className="settings-actions"><button className="secondary-button" type="button" disabled={busy || !data?.notifications.configured} onClick={sendTest}>{t("发送测试通知")}</button><button className="primary-button" disabled={busy}>{t("保存通知设置")}</button></div></form></section>
    <section className="settings-section"><div className="settings-section-heading"><div><h2>{t("资源监控")}</h2><p>{t("每分钟记录一次运行中容器的 CPU 和内存使用率，历史保留 7 天。")}</p></div><div className="settings-actions"><select aria-label={t("监控历史范围")} value={hours} onChange={e => setHours(Number(e.target.value))}><option value={6}>{t("最近 6 小时")}</option><option value={24}>{t("最近 24 小时")}</option><option value={168}>{t("最近 7 天")}</option></select><button className="secondary-button" disabled={busy} onClick={sample}>{t("立即采样")}</button></div></div><form className="settings-form settings-thresholds" onSubmit={event => submit(event, async () => { await api('/api/monitoring/settings', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(thresholds) }); setMessage(t("告警阈值已保存")) })}><label>{t("CPU 告警阈值 (%)")}<input type="number" min="0" max="100" step="1" value={thresholds.cpuPercent} onChange={e => setThresholds({ ...thresholds, cpuPercent: Number(e.target.value) })}/></label><label>{t("内存告警阈值 (%)")}<input type="number" min="0" max="100" step="1" value={thresholds.memoryPercent} onChange={e => setThresholds({ ...thresholds, memoryPercent: Number(e.target.value) })}/></label><button className="secondary-button" disabled={busy}>{t("保存阈值")}</button></form><div className="settings-charts">{data && Object.entries(data.history).map(([name, points]) => <MetricChart key={name} name={name} points={points}/>)}{data && !Object.keys(data.history).length && <p className="settings-empty">{t("所选时间范围内没有监控数据。首次采样可能需要一分钟。")}</p>}</div></section>
    <section className="settings-section"><div className="settings-section-heading"><div><h2>{t("安全审计")}</h2><p>{t("最近 200 条登录、设置变更和任务结果。")}</p></div></div><div className="settings-table-wrap"><table role="table" className="responsive-table"><thead role="rowgroup"><tr role="row"><th role="columnheader">{t("时间")}</th><th role="columnheader">{t("操作")}</th><th role="columnheader">{t("详情")}</th><th role="columnheader">{t("来源")}</th></tr></thead><tbody role="rowgroup">{data?.events.map(item => <tr role="row" key={item.id}><td role="cell" data-label={t("时间")}>{new Date(item.createdAt).toLocaleString(language)}</td><td role="cell" data-label={t("操作")}><code>{item.action}</code></td><td role="cell" data-label={t("详情")}>{item.detail}</td><td role="cell" data-label={t("来源")}>{item.remote || t("系统")}</td></tr>)}{data && !data.events.length && <tr role="row"><td role="cell" data-table-wide="" colSpan="4">{t("暂无审计记录")}</td></tr>}</tbody></table></div></section>
  </div>
}

function MetricChart({ name, points }) {
  const recent = points
  const line = key => recent.map((point, index) => `${recent.length < 2 ? 320 : index * 640 / (recent.length - 1)},${130 - Math.max(0, Math.min(100, point[key])) * 1.2}`).join(' ')
  const latest = recent[recent.length - 1]
  return <article className="settings-chart"><div><strong>{name}</strong><span>CPU {latest?.cpuPercent.toFixed(1)}{t("% · 内存")} {latest?.memoryPercent.toFixed(1)}%</span></div><svg viewBox="0 0 640 140" role="img" aria-label={t("{0} CPU 与内存历史曲线", name)}><path d="M0 10H640 M0 70H640 M0 130H640"/><polyline className="settings-cpu-line" points={line('cpuPercent')}/><polyline className="settings-memory-line" points={line('memoryPercent')}/></svg><small>CPU <i/> {t("内存")} <i className="memory-key"/></small></article>
}

function UpdatesPage() {
  const confirmAction = useConfirm()
  const [tasks, setTasks] = useState(null), [projects, setProjects] = useState([]), [containers, setContainers] = useState([]), [volumes, setVolumes] = useState([]), [directoryTarget, setDirectoryTarget] = useState(''), [backups, setBackups] = useState([]), [editing, setEditing] = useState(null), [error, setError] = useState(''), [message, setMessage] = useState(''), [busy, setBusy] = useState(false), [job, setJob] = useState(null)
  const load = async () => { try { const [automation, projectData, containerData, volumeData, backupData] = await Promise.all([api('/api/automation'), api('/api/projects'), api('/api/containers'), api('/api/volumes'), api('/api/backups')]); setTasks(automation.tasks || []); setProjects(projectData.projects || []); setContainers(containerData.error ? [] : containerData.containers || []); setVolumes(volumeData.volumes || []); setBackups(backupData.backups || []); setError(containerData.error || '') } catch (e) { setError(e.message) } }
  useEffect(() => { load() }, [])
  useEffect(() => { if (!job || ['succeeded', 'failed'].includes(job.status)) return undefined; const timer = setInterval(async () => { try { const next = await api(`/api/jobs/${job.id}`); setJob(next); if (['succeeded', 'failed'].includes(next.status)) { setBusy(false); load() } } catch (e) { setError(e.message) } }, 1000); return () => clearInterval(timer) }, [job?.id, job?.status])
  const save = async event => { event.preventDefault(); setBusy(true); setError(''); try { const task = { ...editing, targets: editing.targets.filter(Boolean), intervalMinutes: Number(editing.intervalMinutes), delayMinutes: Number(editing.delayMinutes || 0) }; const saved = await api(`/api/automation/tasks${task.id ? `/${task.id}` : ''}`, { method: task.id ? 'PUT' : 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(task) }); setTasks(current => task.id ? current.map(item => item.id === saved.id ? saved : item) : [...current, saved]); setEditing(null) } catch (e) { setError(e.message) } finally { setBusy(false) } }
  const run = async id => { setBusy(true); setError(''); try { setJob(await api(`/api/automation/tasks/${id}/run`, { method: 'POST' })) } catch (e) { setBusy(false); setError(e.message) } }
  const remove = async id => { if (!await confirmAction(t("删除此自动化任务？"))) return; try { await api(`/api/automation/tasks/${id}`, { method: 'DELETE' }); setTasks(current => current.filter(item => item.id !== id)) } catch (e) { setError(e.message) } }
  const restore = async item => {
    const target = item.kind === 'directory' ? prompt(t("请输入已存在且为空的恢复目录路径。")) : ''
    if (item.kind === 'directory' && !target) return
    const description = item.kind === 'directory' ? t("恢复到目录 {0}", target) : t("将归档内容合并恢复到数据卷 {0}", item.volume)
    if (!await confirmAction(t("{0}。继续？", description))) return
    setBusy(true); setError(''); setMessage('')
    try { await api(`/api/backups/${encodeURIComponent(item.id)}/restore`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ target }) }); setMessage(t("备份恢复完成")) } catch (e) { setError(e.message) } finally { setBusy(false) }
  }
  const toggle = async task => { try { const saved = await api(`/api/automation/tasks/${task.id}`, { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ ...task, enabled: !task.enabled }) }); setTasks(current => current.map(item => item.id === saved.id ? saved : item)) } catch (e) { setError(e.message) } }
  const targetLabel = task => task.targets.map(target => task.type === 'image-update' ? (containers.find(c => c.project === target)?.name || target) : task.type === 'volume-backup' || task.type === 'directory-backup' ? target : (containers.find(c => c.id === target || c.name === target)?.name || target)).join(', ')
  const newTask = type => { setDirectoryTarget(''); setEditing({ name: type === 'image-update' ? t("镜像更新") : type === 'volume-backup' ? t("数据卷备份") : type === 'directory-backup' ? t("目录备份") : t("容器重启"), type, enabled: true, intervalMinutes: 360, targets: [], delayMinutes: 0, retentionCount: ['volume-backup', 'directory-backup'].includes(type) ? 7 : null }) }
  if (!tasks) return <div className="page automation-page"><section className="section-heading"><div><p className="eyebrow">AUTOMATION</p><h1>{t("自动化任务")}</h1></div></section>{error && <div className="resource-message error">{error}</div>}</div>
  return <div className="page automation-page">
    <section className="automation-heading"><div><p className="eyebrow">OPERATIONS / SCHEDULES</p><h1>{t("自动化任务")}</h1><p>{t("为容器、Compose 项目、数据卷和目录配置独立运行计划。")}</p></div><button className="primary-button" onClick={() => newTask('image-update')}><Plus size={15}/>{t("新建任务")}</button></section>
    {error && <div className="resource-message error">{error}</div>}
    {message && <div className="resource-message" role="status">{message}</div>}
    {job && <section className={`automation-run ${job.status}`}><div><span className="automation-run-dot"/><strong>{job.step}</strong><small>{job.status === 'succeeded' ? t("已完成") : job.status === 'failed' ? job.error : t("执行中")}</small></div><button className="icon-button" aria-label={t("关闭执行状态")} onClick={() => setJob(null)}><X size={15}/></button></section>}
    <div className="automation-summary"><div><span>{t("任务总数")}</span><strong>{tasks.length}</strong></div><div><span>{t("已启用")}</span><strong>{tasks.filter(task => task.enabled).length}</strong></div><div><span>{t("执行类型")}</span><strong>{new Set(tasks.map(task => task.type)).size}</strong></div></div>
    <section className="automation-list"><div className="automation-list-head"><div><h2>{t("计划列表")}</h2><span>{tasks.length} {t("个计划任务")}</span></div><button className="icon-button" aria-label={t("刷新任务")} onClick={load}><RefreshCw size={15}/></button></div>
      {tasks.length ? <div className="automation-table-wrap"><table role="table" className="responsive-table automation-table"><thead role="rowgroup"><tr role="row"><th role="columnheader">{t("任务")}</th><th role="columnheader">{t("目标")}</th><th role="columnheader">{t("执行周期")}</th><th role="columnheader">{t("最近尝试 / 成功")}</th><th role="columnheader">{t("状态")}</th><th role="columnheader"><span className="sr-only">{t("操作")}</span></th></tr></thead><tbody role="rowgroup">{tasks.map(task => <tr role="row" key={task.id}><td role="cell" data-table-wide=""><div className="automation-task-title"><span className={`automation-type-icon ${task.type}`} >{task.type === 'image-update' ? <RefreshCw size={15}/> : task.type === 'volume-backup' || task.type === 'directory-backup' ? <HardDrive size={15}/> : <Container size={15}/>}</span><div><strong>{task.name}</strong><small>{task.type === 'image-update' ? t("镜像更新") : task.type === 'volume-backup' ? t("数据卷备份") : task.type === 'directory-backup' ? t("目录备份") : t("容器重启")}</small></div></div></td><td role="cell" data-label={t("目标")} className="automation-targets" title={targetLabel(task)}>{targetLabel(task)}</td><td role="cell" data-label={t("执行周期")}>{t("每")} {task.intervalMinutes} {t("分钟")}{['volume-backup', 'directory-backup'].includes(task.type) && <small> · {task.retentionCount ? '保留 ' + task.retentionCount + ' 份' : t("保留全部")}</small>}</td><td role="cell" data-label={t("最近尝试 / 成功")}>{task.lastAttempt && <small>{t("尝试")} {new Date(task.lastAttempt).toLocaleString(language)}<br/></small>}{task.lastRun ? t("成功 {0}", new Date(task.lastRun).toLocaleString(language)) : t("尚无成功记录")}</td><td role="cell" data-label={t("状态")}><button className={`automation-enabled ${task.enabled ? 'on' : ''}`} aria-label={task.enabled ? t("停用任务") : t("启用任务")} aria-pressed={task.enabled} onClick={() => toggle(task)}><i/></button><span className="automation-state-label">{task.enabled ? t("启用") : t("停用")}</span></td><td role="cell" data-table-wide=""><div className="automation-actions"><button aria-label={t("立即运行")} title={t("立即运行")} disabled={busy} onClick={() => run(task.id)}><Play size={14}/></button><button aria-label={t("编辑任务")} title={t("编辑任务")} onClick={() => { setDirectoryTarget(task.type === 'directory-backup' ? task.targets[0] || '' : ''); setEditing({ ...task, targets: [...task.targets] }) }}><Settings2 size={14}/></button><button aria-label={t("删除任务")} title={t("删除任务")} onClick={() => remove(task.id)}><Trash2 size={14}/></button></div></td></tr>)}</tbody></table></div> : <div className="automation-empty"><Clock3 size={24}/><strong>{t("还没有计划任务")}</strong><span>{t("创建镜像更新、容器重启、数据卷或目录备份计划。")}</span><button className="secondary-button" onClick={() => newTask('image-update')}><Plus size={14}/>{t("创建第一个任务")}</button></div>}
    </section>
    <section className="automation-types"><span>{t("可用任务类型")}</span><button onClick={() => newTask('image-update')}><RefreshCw size={16}/><strong>{t("镜像更新")}</strong><small>{t("检查所选 Compose 项目的镜像并重新部署")}</small><ArrowUpRight size={15}/></button><button onClick={() => newTask('container-restart')}><Container size={16}/><strong>{t("容器重启")}</strong><small>{t("按计划重启一个或多个容器")}</small><ArrowUpRight size={15}/></button><button onClick={() => newTask('volume-backup')}><HardDrive size={16}/><strong>{t("数据卷备份")}</strong><small>{t("定期备份选中的 Docker 数据卷")}</small><ArrowUpRight size={15}/></button><button onClick={() => { setDirectoryTarget(''); newTask('directory-backup') }}><HardDrive size={16}/><strong>{t("目录备份")}</strong><small>{t("定期备份容器内可见的文件系统目录")}</small><ArrowUpRight size={15}/></button></section>
    <section className="panel update-history"><div className="panel-head"><div><h2>{t("备份记录")}</h2><p>{t("归档保存在 Dockdog 数据目录的 backups 文件夹中。")}</p></div></div>{backups.length ? <div className="table-wrap"><table role="table" className="responsive-table"><thead role="rowgroup"><tr role="row"><th role="columnheader">{t("类型")}</th><th role="columnheader">{t("目标")}</th><th role="columnheader">{t("创建时间")}</th><th role="columnheader">{t("大小")}</th><th role="columnheader">SHA-256</th><th/></tr></thead><tbody role="rowgroup">{backups.map(item => <tr role="row" key={item.id}><td role="cell" data-label={t("类型")}>{item.kind === "directory" ? t("目录") : t("数据卷")}<small>{item.encrypted ? t("已加密") : t("未加密")}</small></td><td role="cell" data-label={t("目标")}>{item.volume}</td><td role="cell" data-label={t("创建时间")}>{new Date(item.createdAt).toLocaleString(language)}</td><td role="cell" data-label={t("大小")}>{(item.size / 1024 / 1024).toFixed(2)} MiB</td><td role="cell" data-label="SHA-256" title={item.sha256}><code>{item.sha256.slice(0, 16)}…</code></td><td role="cell" data-table-wide=""><div className="row-actions"><button title={t("恢复备份")} aria-label={t("恢复 {0} 备份", item.volume)} disabled={busy} onClick={() => restore(item)}><RefreshCw size={14}/></button><a className="secondary-button" href={'/api/backups/' + encodeURIComponent(item.id) + '/download'}>{t("下载")}</a></div></td></tr>)}</tbody></table></div> : <p className="automation-no-targets">{t("暂无备份记录")}</p>}</section>
    {editing && <div className="automation-overlay" role="presentation" onMouseDown={event => { if (event.target === event.currentTarget) setEditing(null) }}><form className="automation-editor" onSubmit={save} aria-label={t("自动化任务编辑")}><header><div><p className="eyebrow">{editing.id ? 'EDIT SCHEDULE' : 'NEW SCHEDULE'}</p><h2>{editing.id ? t("编辑计划") : t("新建计划")}</h2></div><button type="button" className="icon-button" aria-label={t("关闭")} onClick={() => setEditing(null)}><X size={16}/></button></header><label>{t("任务名称")}<input required maxLength="80" value={editing.name} onChange={event => setEditing({ ...editing, name: event.target.value })}/></label><label>{t("任务类型")}<select value={editing.type} onChange={event => setEditing({ ...editing, type: event.target.value, targets: [], retentionCount: ['volume-backup', 'directory-backup'].includes(event.target.value) ? editing.retentionCount ?? 7 : null })}><option value="image-update">{t("镜像更新")}</option><option value="container-restart">{t("容器重启")}</option><option value="volume-backup">{t("数据卷备份")}</option><option value="directory-backup">{t("目录备份")}</option></select></label><label>{t("执行间隔")}<select value={editing.intervalMinutes} onChange={event => setEditing({ ...editing, intervalMinutes: Number(event.target.value) })}><option value={15}>{t("每 15 分钟")}</option><option value={60}>{t("每小时")}</option><option value={360}>{t("每 6 小时")}</option><option value={720}>{t("每 12 小时")}</option><option value={1440}>{t("每天")}</option><option value={10080}>{t("每周")}</option></select></label>{editing.type === 'image-update' && <label>{t("新镜像稳定等待（分钟）")}<input type="number" min="0" max="10080" value={editing.delayMinutes || 0} onChange={event => setEditing({ ...editing, delayMinutes: Number(event.target.value) })}/></label>}{['volume-backup', 'directory-backup'].includes(editing.type) && <label>{t("每个目标保留份数")}<input type="number" min="1" max="100" placeholder={t("留空表示不自动清理")} value={editing.retentionCount ?? ''} onChange={event => setEditing({ ...editing, retentionCount: event.target.value === '' ? null : Number(event.target.value) })}/></label>}{editing.type === 'directory-backup' && <label>{t("目录路径")}<input required placeholder={t("例如 /data/media")} value={directoryTarget} onChange={event => { const value = event.target.value; setDirectoryTarget(value); setEditing(current => ({ ...current, targets: value ? [value] : [] })) }} /></label>}{editing.type !== "directory-backup" && <fieldset><legend>{t("选择")}{editing.type === 'volume-backup' ? t("数据卷") : editing.type === 'directory-backup' ? t("文件系统目录") : t("容器")}<span>{t("可多选")}</span></legend><div className="automation-target-list">{(editing.type === 'image-update' ? containers.filter(container => container.project && projects.some(project => project.name === container.project)).map(container => ({ value: container.project, label: container.name, detail: t("{0} · Compose 项目 {1}", container.image, container.project) })) : editing.type === 'volume-backup' ? volumes.map(volume => ({ value: volume.name, label: volume.name, detail: volume.driver || t("Docker 数据卷") })) : editing.type === 'directory-backup' ? (directoryTarget ? [{ value: directoryTarget, label: directoryTarget, detail: t("Docker 容器内可见的绝对路径") }] : []) : containers.map(container => ({ value: container.id, label: container.name, detail: `${container.image} · ${container.state}` }))).map(target => <label key={target.value + target.label} className="automation-target-option"><input type="checkbox" checked={editing.targets.includes(target.value)} onChange={event => setEditing({ ...editing, targets: event.target.checked ? [...new Set([...editing.targets, target.value])] : editing.targets.filter(value => value !== target.value) })}/><span><strong>{target.label}</strong><small>{target.detail}</small></span></label>)}{(editing.type === 'image-update' ? containers.filter(container => container.project && projects.some(project => project.name === container.project)) : editing.type === 'volume-backup' ? volumes : editing.type === 'directory-backup' ? (directoryTarget ? [directoryTarget] : []) : containers).length === 0 && <p className="automation-no-targets">{editing.type === 'image-update' ? t("没有关联到已保存 Compose 项目的容器") : editing.type === 'volume-backup' ? t("未发现 Docker 数据卷") : editing.type === 'directory-backup' ? t("请填写目录路径") : t("未发现 Docker 容器")}</p>}</div></fieldset>}{editing.type === 'image-update' && <p className="automation-note">{t("容器所属 Compose 项目会整体重新部署；同项目选择多个容器只创建一个目标。")}</p>}<label className="automation-enable"><input type="checkbox" checked={editing.enabled} onChange={event => setEditing({ ...editing, enabled: event.target.checked })}/>{t("创建后立即启用")}</label><footer><button type="button" className="secondary-button" onClick={() => setEditing(null)}>{t("取消")}</button><button className="primary-button" disabled={busy}><Check size={15}/>{t("保存计划")}</button></footer></form></div>}
  </div>
}

const resourceConfig = {
  images: { title: t("镜像"), path: '/api/images', key: 'images', columns: [['repository', t("仓库")], ['tag', t("标签")], ['size', t("大小")], ['createdAt', t("创建时间")]], id: item => item.id, label: item => `${item.repository}:${item.tag}` },
  volumes: { title: t("数据卷"), path: '/api/volumes', key: 'volumes', columns: [['driver', t("驱动")], ['mountpoint', t("挂载点")]], id: item => item.name, label: item => item.name },
  networks: { title: t("网络"), path: '/api/networks', key: 'networks', columns: [['driver', t("驱动")], ['scope', t("范围")]], id: item => item.id, label: item => item.name },
}

function ResourcePage({ kind }) {
  const confirmAction = useConfirm()
  const config = resourceConfig[kind]
  const [items, setItems] = useState([]), [query, setQuery] = useState(''), [loading, setLoading] = useState(true), [error, setError] = useState(''), [imageRef, setImageRef] = useState(''), [job, setJob] = useState(null), [selected, setSelected] = useState([]), [newName, setNewName] = useState(''), [newDriver, setNewDriver] = useState('bridge'), [detail, setDetail] = useState(null)
  const [imageChecks, setImageChecks] = useState({})
  const load = async () => { setLoading(true); setError(''); try { const data = await api(config.path); setItems(data[config.key] || []) } catch (e) { setError(e.message) } finally { setLoading(false) } }
  useEffect(() => { load() }, [kind])
  useEffect(() => {
    if (!job || ['succeeded', 'failed'].includes(job.status)) return undefined
    let fallback
    let closed = false
    const apply = next => {
      if (closed) return
      setJob(next)
      if (['succeeded', 'failed'].includes(next.status)) {
        if (fallback) clearInterval(fallback)
        if (next.status === 'succeeded') load()
      }
    }
    const stream = new EventSource(`/api/jobs/${job.id}/events`)
    stream.addEventListener('job', event => { try { apply(JSON.parse(event.data)) } catch {} })
    stream.onerror = () => {
      stream.close()
      if (fallback) return
      fallback = setInterval(async () => { try { apply(await api(`/api/jobs/${job.id}`)) } catch {} }, 1500)
    }
    return () => { closed = true; stream.close(); if (fallback) clearInterval(fallback) }
  }, [job?.id, job?.status])
  const remove = async item => {
    const message = kind === 'volumes' ? t("删除数据卷 {0} 会永久删除卷内数据。确认继续？", config.label(item)) : t("删除{0} {1}？", config.title, config.label(item))
    if (!await confirmAction(message)) return
    try { await api(`${config.path}/${encodeURIComponent(config.id(item))}`, { method: 'DELETE' }); await load() } catch (e) { setError(e.message) }
  }
  const pull = async event => {
    event.preventDefault()
    try {
      const result = await api('/api/images/pull', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ image: imageRef.trim() }) })
      setJob({ ...result, id: result.id || result.jobId })
      setImageRef('')
    } catch (e) { setError(e.message) }
  }
  const create = async event => {
    event.preventDefault()
    try { await api(config.path, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(kind === 'volumes' ? { name: newName.trim() } : { name: newName.trim(), driver: newDriver }) }); setNewName(''); await load() } catch (e) { setError(e.message) }
  }
  const inspect = async item => {
    try { setDetail(await api(`${config.path}/${encodeURIComponent(config.id(item))}/details`)) } catch (e) { setError(e.message) }
  }
  const checkImage = async (reference, key) => {
    setImageChecks(current => ({ ...current, [key]: { status: 'checking' } }))
    try {
      const result = await api(`/api/images/check?image=${encodeURIComponent(reference)}`)
      setImageChecks(current => ({ ...current, [key]: { status: result.updateAvailable ? 'available' : 'current' } }))
    } catch (e) {
      setImageChecks(current => ({ ...current, [key]: { status: 'failed', error: e.message } }))
    }
  }
  const bulkDelete = async () => {
    if (!await confirmAction(t("删除选中的 {0} 个镜像？正在使用的镜像会被 Docker 拒绝删除。", selected.length))) return
    try { const result = await api('/api/images/bulk-delete', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ ids: selected }) }); setSelected([]); if (result.failed?.length) setError(result.failed.join('\n')); await load() } catch (e) { setError(e.message) }
  }
  const prune = async () => {
    if (!await confirmAction(t("仅清理没有标签且未被容器使用的悬空镜像。继续？"))) return
    try { const result = await api('/api/images/prune', { method: 'POST' }); setError(result.output || t("悬空镜像清理完成")); await load() } catch (e) { setError(e.message) }
  }
  const filtered = items.filter(item => Object.values(item).join(' ').toLowerCase().includes(query.toLowerCase()))
  return <div className="page resource-page">
    <section className="section-heading"><div><p className="eyebrow">DOCKER RESOURCES</p><h1>{config.title}</h1><p>{t("本地 Docker Engine 中的")}{config.title}{t("清单")}</p></div><button className="icon-button" onClick={load} aria-label={t("刷新清单")}><RefreshCw size={16}/></button></section>
    {kind === 'images' && <form className="resource-pull" onSubmit={pull}><label htmlFor="image-reference">{t("镜像名称")}</label><input id="image-reference" value={imageRef} onChange={e => setImageRef(e.target.value)} placeholder={t("例如 nginx:alpine")} disabled={job && !['succeeded', 'failed'].includes(job.status)} /><button className="primary-button" disabled={!imageRef.trim() || (job && !['succeeded', 'failed'].includes(job.status))}><ArrowDownToLine size={15}/>{t("拉取镜像")}</button></form>}
    {['volumes', 'networks'].includes(kind) && <form className="resource-pull" onSubmit={create}><label htmlFor="resource-name">{kind === 'volumes' ? t("新建数据卷") : t("新建网络")}</label><input id="resource-name" required pattern="[A-Za-z0-9][A-Za-z0-9_.-]*" maxLength="128" value={newName} onChange={e => setNewName(e.target.value)} placeholder={kind === 'volumes' ? t("例如 media_data") : t("例如 media_net")} />{kind === 'networks' && <select aria-label={t("网络驱动")} value={newDriver} onChange={e => setNewDriver(e.target.value)}><option value="bridge">bridge</option><option value="overlay">overlay</option><option value="macvlan">macvlan</option><option value="ipvlan">ipvlan</option></select>}<button className="primary-button"><Plus size={15}/>{t("创建")}</button></form>}
    {job && kind === 'images' && <div className={`resource-message ${job.status === 'failed' ? 'error' : ''}`} role="status">{job.step || (job.status === 'queued' ? t("等待拉取") : t("正在拉取"))} {job.error && `：${job.error}`}</div>}
    {error && <div className="health-banner resource-error" role="alert"><span className="health-banner-dot"/><p>{error}</p><button className="secondary-button" onClick={load}>{t("重试")}</button></div>}
    <section className="panel resource-panel"><div className="panel-head"><div><h2>{items.length} {t("项")}</h2><p>{loading ? t("正在读取 Docker 清单") : kind === 'images' ? t("支持查看详情、批量删除与清理悬空镜像") : t("查看资源详情与使用中的容器")}</p></div><div className="panel-tools"><label className="search"><Search size={15}/><input aria-label={t("搜索{0}", config.title)} value={query} onChange={e => setQuery(e.target.value)} placeholder={t("筛选清单")} /></label>{kind === 'images' && <><label className="resource-select-all"><input aria-label={t("选择当前镜像")} type="checkbox" checked={filtered.length > 0 && filtered.every(item => selected.includes(config.id(item)))} onChange={event => setSelected(event.target.checked ? [...new Set([...selected, ...filtered.map(config.id)])] : selected.filter(id => !filtered.some(item => config.id(item) === id)))} />{t("选择当前镜像")}</label><button className="secondary-button" type="button" onClick={prune}>{t("清理悬空镜像")}</button><button className="secondary-button" type="button" disabled={!selected.length} onClick={bulkDelete}><Trash2 size={14}/>{t("删除")} {selected.length}</button></>}</div></div>
      {loading ? <div className="table-skeleton"><div className="skeleton-row"><span/><span/><span/><span/></div><div className="skeleton-row"><span/><span/><span/><span/></div></div> : error && !items.length ? null : !filtered.length ? <div className="empty"><Box size={22}/><strong>{query ? t("没有匹配项") : t("还没有{0}", config.title)}</strong></div> : <div className="table-wrap"><table role="table" className="responsive-table"><thead role="rowgroup"><tr role="row"><th role="columnheader">{t("名称")}</th>{config.columns.map(([field, label]) => <th role="columnheader" key={field}>{label}</th>)}<th role="columnheader" /></tr></thead><tbody role="rowgroup">{filtered.map(item => {
        const reference = config.label(item)
        const rowKey = kind === 'images' ? `${reference}@${item.id}` : config.id(item)
        const checkable = kind === 'images' && item.repository && item.tag && item.repository !== '<none>' && item.tag !== '<none>'
        const check = checkable ? imageChecks[rowKey] : null
        return <tr role="row" key={rowKey}><td role="cell" data-table-wide=""><div className="resource-table-name">{kind === 'images' && <input aria-label={t("选择 {0}", config.label(item))} type="checkbox" checked={selected.includes(config.id(item))} onChange={event => setSelected(event.target.checked ? [...selected, config.id(item)] : selected.filter(id => id !== config.id(item)))} />}<div className="resource-name"><strong>{config.label(item)}</strong><small>{item.id && item.name ? item.id : ''}</small>
        {check && <div role="status" className="image-check-status">
          <span className={`status-pill ${check.status === 'available' ? 'running' : ''}`}>{{
            checking: t("正在检查 Registry…"),
            available: t("有可用更新"),
            current: t("与远端一致"),
            failed: t("检查更新失败"),
          }[check.status]}</span>
          {check.error && <small>{check.error}</small>}
        </div>}
        </div></div></td>{config.columns.map(([field, label]) => <td role="cell" data-label={label} className="resource-value" key={field}>{item[field] || '—'}</td>)}<td role="cell" data-table-wide=""><div className="row-actions">{checkable && <button className="image-check-button" aria-label={t("检查 {0} 的镜像更新", reference)} disabled={check?.status === 'checking'} onClick={() => checkImage(reference, rowKey)}><RefreshCw size={13}/>{t("检查更新")}</button>}<button title={t("查看详情")} aria-label={t("查看 {0} 详情", config.label(item))} onClick={() => inspect(item)}><Info size={14}/></button><button className="danger" title={t("删除{0}", config.title)} aria-label={t("删除 {0}", config.label(item))} onClick={() => remove(item)}><Trash2 size={14}/></button></div></td></tr>})}</tbody></table></div>}
    </section>
    {detail && <Modal close={() => setDetail(null)}><div className="modal-title"><div><p className="eyebrow">DOCKER RESOURCE</p><h2>{detail.name || detail.repoTags?.[0] || detail.id}</h2></div><button className="icon-button" aria-label={t("关闭详情")} onClick={() => setDetail(null)}><X size={17}/></button></div><pre className="resource-detail-json">{JSON.stringify(detail, null, 2)}</pre></Modal>}
  </div>
}

function RegistryPage() {
  const confirmAction = useConfirm()
  const [registries, setRegistries] = useState([]), [mirrors, setMirrors] = useState([]), [registry, setRegistry] = useState(''), [username, setUsername] = useState(''), [password, setPassword] = useState(''), [mirrorText, setMirrorText] = useState(''), [error, setError] = useState(''), [busy, setBusy] = useState(false), [copied, setCopied] = useState(false)
  const load = async () => { setError(''); try { const data = await api('/api/registries'); setRegistries(data.registries || []); setMirrors(data.mirrors || []); setMirrorText((data.mirrors || []).join('\n')) } catch (e) { setError(e.message) } }
  useEffect(() => { load() }, [])
  const login = async event => { event.preventDefault(); setBusy(true); setError(''); try { await api('/api/registries/login', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ registry, username, password }) }); setRegistry(''); setUsername(''); setPassword(''); await load() } catch (e) { setError(e.message) } finally { setBusy(false) } }
  const remove = async address => { if (!await confirmAction(t("移除 {0} 的仓库凭据？", address))) return; setBusy(true); setError(''); try { await api(`/api/registries/${encodeURIComponent(address)}`, { method: 'DELETE' }); await load() } catch (e) { setError(e.message) } finally { setBusy(false) } }
  const saveMirrors = async event => { event.preventDefault(); setBusy(true); setError(''); try { const result = await api('/api/registries/mirrors', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ mirrors: mirrorText.split('\n').map(value => value.trim()).filter(Boolean) }) }); setMirrors(result.mirrors || []) } catch (e) { setError(e.message) } finally { setBusy(false) } }
  const copyConfig = async () => { await navigator.clipboard.writeText(JSON.stringify({ 'registry-mirrors': mirrors }, null, 2)); setCopied(true); setTimeout(() => setCopied(false), 1500) }
  return <div className="page registry-page"><section className="section-heading"><div><p className="eyebrow">DOCKER REGISTRIES</p><h1>{t("仓库凭据与镜像源")}</h1><p>{t("凭据由 Dockdog 保存在受限目录，并用于拉取镜像和 Compose 部署。")}</p></div><button className="icon-button" onClick={load} aria-label={t("刷新仓库设置")}><RefreshCw size={16}/></button></section>
    {error && <div className="health-banner resource-error" role="alert"><span className="health-banner-dot"/><p>{error}</p></div>}
    <section className="panel registry-section"><div className="panel-head"><div><h2>{t("私有仓库登录")}</h2><p>{t("Docker Hub、GHCR 或自建 Registry")}</p></div></div><form className="registry-login" onSubmit={login}><label>{t("仓库地址")}<input required value={registry} onChange={e => setRegistry(e.target.value)} placeholder="ghcr.io" autoComplete="url" /></label><label>{t("用户名")}<input required value={username} onChange={e => setUsername(e.target.value)} autoComplete="username" /></label><label>{t("密码或访问令牌")}<input required type="password" value={password} onChange={e => setPassword(e.target.value)} autoComplete="new-password" /></label><button className="primary-button" disabled={busy}><KeyRound size={15}/>{busy ? t("处理中…") : t("登录仓库")}</button></form>
      <div className="registry-table-wrap"><table role="table" className="responsive-table registry-table"><thead role="rowgroup"><tr role="row"><th role="columnheader">{t("仓库地址")}</th><th role="columnheader">{t("用户名")}</th><th role="columnheader">{t("状态")}</th><th role="columnheader" /></tr></thead><tbody role="rowgroup">{registries.map(item => <tr role="row" key={item.registry}><td role="cell" data-table-wide="">{item.registry}</td><td role="cell" data-label={t("用户名")}>{item.username || t("已保存凭据")}</td><td role="cell" data-label={t("状态")}><span className="status-pill running">{t("已配置")}</span></td><td role="cell" data-table-wide=""><button className="icon-button" aria-label={t("移除 {0} 凭据", item.registry)} title={t("移除凭据")} disabled={busy} onClick={() => remove(item.registry)}><Trash2 size={14}/></button></td></tr>)}{!registries.length && <tr role="row"><td role="cell" data-table-wide="" colSpan="4" className="registry-empty">{t("尚未添加仓库凭据")}</td></tr>}</tbody></table></div>
    </section>
    <section className="panel registry-section"><div className="panel-head"><div><h2>{t("Docker 镜像源")}</h2><p>{t("地址将保存为宿主机 Docker Engine 的 registry-mirrors 设置")}</p></div></div><form className="mirror-form" onSubmit={saveMirrors}><label htmlFor="registry-mirrors">{t("镜像源地址，每行一个")}</label><textarea id="registry-mirrors" value={mirrorText} onChange={e => setMirrorText(e.target.value)} placeholder="https://mirror.example.com" spellCheck="false"/><div className="mirror-note">{t("Dockdog 通过 Docker socket 管理 Engine，无法在运行中修改宿主机配置。保存后请将下方片段合并到 Docker daemon.json 并重启 Docker Engine。")}</div><div className="mirror-actions"><button className="secondary-button" type="button" onClick={copyConfig}><Copy size={14}/>{copied ? t("已复制") : t("复制配置片段")}</button><button className="primary-button" disabled={busy}>{busy ? t("保存中…") : t("保存镜像源")}</button></div></form><pre className="daemon-config">{JSON.stringify({ 'registry-mirrors': mirrors }, null, 2)}</pre></section>
  </div>
}

function PortsPage() {
  const confirmAction = useConfirm()
  const [ports, setPorts] = useState([]), [range, setRange] = useState({ start: 1, end: 65535 }), [protocol, setProtocol] = useState('all'), [source, setSource] = useState('all'), [status, setStatus] = useState('all'), [query, setQuery] = useState(''), [owner, setOwner] = useState(''), [reservePort, setReservePort] = useState(''), [reserveProtocol, setReserveProtocol] = useState('tcp'), [reserveExpiry, setReserveExpiry] = useState(0), [importText, setImportText] = useState(''), [error, setError] = useState(''), [loading, setLoading] = useState(true), [saving, setSaving] = useState(false)
  const load = async () => { setLoading(true); setError(''); try { const data = await api('/api/ports'); setPorts(data.ports || []); setRange({ start: data.start, end: data.end }) } catch (e) { setError(e.message) } finally { setLoading(false) } }
  useEffect(() => { load() }, [])
  const updateRange = async event => { event.preventDefault(); setSaving(true); try { const data = await api('/api/ports/range', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(range) }); setRange({ start: data.start, end: data.end }); await load() } catch (e) { setError(e.message) } finally { setSaving(false) } }
  const updateNote = async (port, value) => { try { await api('/api/ports/note', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ port: port.port, protocol: port.protocol, note: value }) }); setPorts(items => items.map(item => item.port === port.port && item.protocol === port.protocol ? { ...item, note: value } : item)) } catch (e) { setError(e.message) } }
  const reserve = async event => { event.preventDefault(); const label = owner.trim(), port = Number(reservePort); if (!label || !Number.isInteger(port) || port < 1 || port > 65535) { setError(t("请填写有效端口号和预约名称。")); return }; try { await api('/api/ports/reservations', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ port, protocol: reserveProtocol, owner: label, expiresInMinutes: reserveExpiry }) }); setOwner(''); setReservePort(''); await load() } catch (e) { setError(e.message) } }
  const importReservations = async event => { event.preventDefault(); const reservations = importText.split('\n').map(line => line.trim()).filter(Boolean).map(line => { const [rawPort, rawProtocol, owner, rawExpiry = '0'] = line.split(',').map(value => value.trim()); return { port: Number(rawPort), protocol: rawProtocol.toLowerCase(), owner, expiresInMinutes: Number(rawExpiry) } }); if (!reservations.length || reservations.some(item => !Number.isInteger(item.port) || !Number.isInteger(item.expiresInMinutes))) { setError(t("每行格式为：端口,协议,名称,到期分钟")); return }; try { await api('/api/ports/reservations/import', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ reservations }) }); setImportText(''); await load() } catch (e) { setError(e.message) } }
  const release = async port => { if (!await confirmAction(t("释放 {0} {1} 的预约？", port.protocol.toUpperCase(), port.port))) return; try { await api('/api/ports/reservations', { method: 'DELETE', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ port: port.port, protocol: port.protocol }) }); await load() } catch (e) { setError(e.message) } }
  const filtered = ports.filter(port => (protocol === 'all' || port.protocol === protocol) && (source === 'all' || (source === 'reserved' ? !!port.reservedBy : port.source === source)) && (status === 'all' || (status === 'reserved' ? !!port.reservedBy : !port.reservedBy)) && (!query || `${port.port} ${port.service} ${port.note} ${port.reservedBy}`.toLowerCase().includes(query.toLowerCase())))
  return <div className="page ports-page">
    <section className="section-heading"><div><p className="eyebrow">NETWORK / PORTS</p><h1>{t("端口管理")}</h1><p>{t("查看 Docker 发布端口与 Dockdog 网络命名空间中的监听端口。")}</p></div><button type="button" className="icon-button" aria-label={t("刷新端口")} onClick={load}><RefreshCw size={16}/></button></section>
    <form className="port-range-form" onSubmit={updateRange}><strong>{t("扫描范围")}</strong><label>{t("从")}<input type="number" min="1" max="65535" value={range.start} onChange={e => setRange({ ...range, start: Number(e.target.value) })}/></label><span>{t("至")}</span><label>{t("到")}<input type="number" min="1" max="65535" value={range.end} onChange={e => setRange({ ...range, end: Number(e.target.value) })}/></label><button className="secondary-button" disabled={saving}>{t("保存范围")}</button></form>
    <p className="port-scope-note">{t("优先扫描只读挂载的宿主机监听端口，并合并 Docker 发布端口；未挂载宿主机网络信息时只显示 Dockdog 网络空间内的监听。预约会参与 Compose 冲突检查，但不能锁定系统端口。")}</p>
    {error && <div className="resource-message error" role="alert">{error}</div>}
    <section className="panel port-panel"><div className="panel-head"><div><h2>{filtered.length} {t("个端口记录")}</h2><p>{loading ? t("正在读取端口状态") : `TCP + UDP · ${range.start}-${range.end}`}</p></div><div className="panel-tools"><label className="search"><Search size={15}/><input aria-label={t("搜索端口")} placeholder={t("端口或服务")} value={query} onChange={e => setQuery(e.target.value)}/></label></div></div>
      <div className="port-filters"><label>{t("协议")}<select value={protocol} onChange={e => setProtocol(e.target.value)}><option value="all">TCP + UDP</option><option value="tcp">TCP</option><option value="udp">UDP</option></select></label><label>{t("来源")}<select value={source} onChange={e => setSource(e.target.value)}><option value="all">{t("全部来源")}</option><option value="主机">{t("主机")}</option><option value="容器">{t("容器")}</option><option value="reserved">{t("已预约")}</option></select></label><label>{t("状态")}<select value={status} onChange={e => setStatus(e.target.value)}><option value="all">{t("全部状态")}</option><option value="occupied">{t("当前占用")}</option><option value="reserved">{t("仅预约")}</option></select></label><form className="port-reserve-form" onSubmit={reserve}><label>{t("端口")}<input type="number" min="1" max="65535" required value={reservePort} onChange={e => setReservePort(e.target.value)}/></label><label>{t("协议")}<select value={reserveProtocol} onChange={e => setReserveProtocol(e.target.value)}><option value="tcp">TCP</option><option value="udp">UDP</option></select></label><label>{t("预约名称")}<input required maxLength="80" value={owner} onChange={e => setOwner(e.target.value)} placeholder={t("例如 music_tag_web")}/></label><label>{t("有效期")}<select value={reserveExpiry} onChange={e => setReserveExpiry(Number(e.target.value))}><option value={0}>{t("永久")}</option><option value={60}>{t("1 小时")}</option><option value={1440}>{t("1 天")}</option><option value={10080}>{t("7 天")}</option><option value={43200}>{t("30 天")}</option></select></label><button className="secondary-button"><Plus size={14}/>{t("预约")}</button></form></div>
      <details className="port-import"><summary>{t("批量导入预约")}</summary><form onSubmit={importReservations}><label htmlFor="port-import-lines">{t("每行填写端口,协议,名称,到期分钟；0 表示永久")}</label><textarea id="port-import-lines" value={importText} onChange={e => setImportText(e.target.value)} placeholder={'8080,tcp,media,1440\n5353,udp,discovery,0'} /><button className="secondary-button"><Plus size={14}/>{t("导入")}</button></form></details>
      {loading ? <div className="empty">{t("正在扫描端口…")}</div> : !filtered.length ? <div className="empty"><Server size={22}/><strong>{t("没有匹配的端口")}</strong></div> : <div className="table-wrap"><table role="table" className="responsive-table port-table"><thead role="rowgroup"><tr role="row"><th role="columnheader">{t("端口")}</th><th role="columnheader">{t("协议")}</th><th role="columnheader">{t("来源")}</th><th role="columnheader">{t("服务 / 预约")}</th><th role="columnheader">{t("备注")}</th><th role="columnheader">{t("操作")}</th></tr></thead><tbody role="rowgroup">{filtered.map(port => <tr role="row" key={`${port.protocol}-${port.port}`}><td role="cell" data-table-wide=""><strong>{port.port}</strong></td><td role="cell" data-label={t("协议")}>{port.protocol.toUpperCase()}</td><td role="cell" data-label={t("来源")}><span className={`status-pill ${port.source === '容器' ? 'running' : ''}`}>{port.source}</span></td><td role="cell" data-label={t("服务 / 预约")}>{port.reservedBy || port.service || '—'}{port.expiresAt && <small className="port-expiry">{t("到期")} {new Date(port.expiresAt).toLocaleString(language)}</small>}</td><td role="cell" data-label={t("备注")}><input className="port-note" aria-label={t("{0} {1} 备注", port.protocol.toUpperCase(), port.port)} maxLength="200" defaultValue={port.note || ''} placeholder={t("添加备注")} onBlur={e => e.target.value !== (port.note || '') && updateNote(port, e.target.value)}/></td><td role="cell" data-table-wide="">{port.reservedBy ? <button className="icon-button" title={t("释放预约")} aria-label={t("释放 {0} {1}", port.protocol.toUpperCase(), port.port)} onClick={() => release(port)}><Trash2 size={14}/></button> : '—'}</td></tr>)}</tbody></table></div>}
    </section>
  </div>
}

function Overview({ containers, all, running, filter, setFilter, stats, storage, engineError, loading, query, setQuery, reload, act, remove, showLogs, openTerminal, showDetails, openCompose }) {
  const warning = engineError || storage?.error || storage?.writable === false
  const visible = containers.filter(item => filter === 'all' || (filter === 'running' ? item.state === 'running' : item.state !== 'running'))
  return <div className="page"><section className="hero"><div><p className="eyebrow">HOME LAB / DOCKER</p><h1>{t("你的服务，")}<em>{t("一眼掌握。")}</em></h1><p className="hero-copy">{t("为 NAS 设计的 Docker 工作台，部署、更新和排障都在一个安静的界面里完成。")}</p></div><button className="secondary-button" onClick={openCompose}><Play size={15}/>{t("快速部署")}</button></section>{warning && <div className="health-banner"><span className="health-banner-dot"/><div><strong>{engineError ? t("Docker Engine 连接异常") : t("NAS 数据目录需要注意")}</strong><p>{engineError || storage?.error || t("当前数据目录不可写，Compose 项目可能无法保存。")}</p></div><button className="icon-button" onClick={reload} aria-label={t("重新检查")}><RefreshCw size={15}/></button></div>}
    <section className="stats"><Stat label={t("容器总数")} value={all.length} hint={t("查看全部容器")} icon={<Container size={18}/>} active={filter === 'all'} onClick={() => setFilter('all')} /><Stat label={t("运行中")} value={running} hint={t("当前活跃服务")} icon={<Activity size={18}/>} active={filter === 'running'} onClick={() => setFilter('running')} /><Stat label={t("已停止")} value={all.length - running} hint={t("查看已停止容器")} icon={<Square size={17}/>} active={filter === 'stopped'} onClick={() => setFilter('stopped')} /><Stat label={t("存储使用")} value={storage?.error ? '—' : storage ? `${storage.usedPercent.toFixed(0)}%` : '…'} hint={storage?.path || t("等待 NAS 接入")} icon={<HardDrive size={18}/>} /></section>
    <section className="panel container-panel"><div className="panel-head"><div><h2>{filter === 'running' ? t("运行中的容器") : filter === 'stopped' ? t("已停止的容器") : t("全部容器")}</h2><p>{t("本机 Docker Engine 的实时状态")}</p></div><div className="panel-tools"><label className="search"><Search size={15}/><input value={query} onChange={e => setQuery(e.target.value)} placeholder={t("搜索容器或镜像")} /></label><button className="icon-button" onClick={reload} aria-label={t("刷新")}><RefreshCw size={16}/></button></div></div><ContainerTable items={visible} stats={stats} loading={loading} act={act} remove={remove} showLogs={showLogs} openTerminal={openTerminal} showDetails={showDetails} /></section>
    <section className="lower-grid"><div className="panel activity-panel"><div className="panel-head"><div><h2>{t("NAS 使用提示")}</h2><p>{t("减少误操作，数据更安心")}</p></div><span className="live-tag">GUIDE</span></div><div className="guide-list"><Guide icon={<HardDrive size={17}/>} title={t("数据目录独立保存")} text={t("删除容器不会删除 /volume1/docker 下的应用数据。")} /><Guide icon={<Clock3 size={17}/>} title={t("先停止，再更新")} text={t("更新镜像前保留 Compose 配置，方便快速回滚。")} /><Guide icon={<Server size={17}/>} title={t("端口冲突会提前提醒")} text={t("部署前检查 NAS 已占用端口，减少启动失败。")} /></div></div><div className="panel quick-panel"><span className="eyebrow">START HERE</span><h2>{t("把第一个服务")}<br/><em>{t("跑起来。")}</em></h2><p>{t("从模板开始，自动生成适合 NAS 目录结构的 Compose 配置。")}</p><button className="primary-button" onClick={openCompose}>{t("浏览应用模板")} <ArrowUpRight size={15}/></button></div></section></div>
}
function Stat({ label, value, hint, icon, active, onClick }) { const content = <><div className="stat-icon">{icon}</div><span>{label}</span><strong>{value}</strong><small>{hint}</small></>; return onClick ? <button type="button" className={`stat-card stat-filter ${active ? 'selected' : ''}`} onClick={onClick} aria-pressed={active}>{content}</button> : <div className="stat-card">{content}</div> }
function Guide({ icon, title, text }) { return <div className="guide"><span className="guide-icon">{icon}</span><div><strong>{title}</strong><p>{text}</p></div></div> }
function ContainerTable({ items, stats, loading, act, remove, showLogs, openTerminal, showDetails }) { if (loading) return <div className="table-skeleton">{[1, 2, 3].map(row => <div className="skeleton-row" key={row}><span/><span/><span/><span/></div>)}</div>; if (!items.length) return <div className="empty"><Container size={22}/><strong>{t("还没有匹配的容器")}</strong><span>{t("部署一个应用后，它会出现在这里。")}</span></div>; return <div className="table-wrap"><table role="table" className="responsive-table"><thead role="rowgroup"><tr role="row"><th role="columnheader">{t("名称")}</th><th role="columnheader">{t("镜像")}</th><th role="columnheader">{t("状态")}</th><th role="columnheader">{t("健康")}</th><th role="columnheader">CPU</th><th role="columnheader">{t("内存")}</th><th role="columnheader">{t("端口")}</th><th role="columnheader" /></tr></thead><tbody role="rowgroup">{items.map(item => { const resource = stats[item.name] || {}; const health = item.health || (item.state === 'running' ? '—' : ''); return <tr role="row" key={item.id}><td role="cell" data-table-wide=""><div className="name-cell"><span className={`status-dot ${item.state === 'running' ? 'on' : ''}`} /><div><strong>{item.name}</strong><small>{item.id.slice(0, 12)}</small></div></div></td><td role="cell" data-label={t("镜像")} className="image-cell">{item.image}</td><td role="cell" data-label={t("状态")}><span className={`status-pill ${item.state === 'running' ? 'running' : ''}`}>{item.status}</span></td><td role="cell" data-label={t("健康")}><span className={`health-pill ${health === 'healthy' ? 'healthy' : health === 'unhealthy' ? 'unhealthy' : ''}`}>{health || '—'}</span></td><td role="cell" data-label="CPU" className="resource-cell">{resource.cpu || '—'}</td><td role="cell" data-label={t("内存")} className="resource-cell">{resource.memoryPercent || '—'}</td><td role="cell" data-label={t("端口")} className="ports">{item.ports || '—'}</td><td role="cell" data-table-wide=""><div className="row-actions"><button onClick={() => showDetails(item)} title={t("详情")} aria-label={t("查看 {0} 详情", item.name)}><Info size={14}/></button><button onClick={() => act(item.id, item.state === 'running' ? 'stop' : 'start')} title={item.state === 'running' ? t("停止") : t("启动")}>{item.state === 'running' ? <Square size={14}/> : <Play size={14}/>}</button><button onClick={() => openTerminal(item)} title={t("打开命令行")} aria-label={t("打开 {0} 的命令行", item.name)}><TerminalSquare size={14}/></button><button onClick={() => showLogs(item)} title={t("日志")} aria-label={t("查看 {0} 日志", item.name)}><Terminal size={14}/></button><button className="danger" onClick={() => remove(item.id)} title={t("删除")}><Trash2 size={14}/></button></div></td></tr>})}</tbody></table></div> }

function Templates({ onSelect }) {
  const [catalog, setCatalog] = useState(null)
  const [error, setError] = useState('')
  const [query, setQuery] = useState('')
  const [limit, setLimit] = useState(48)
  useEffect(() => {
    let active = true
    api('/api/templates/local').then(apps => {
      if (active) setCatalog(apps)
    }).catch(() => {
      if (active) setError(t("无法加载本地应用目录。"))
    })
    return () => { active = false }
  }, [])
  const keyword = query.trim().toLowerCase()
  const results = [...templates, ...(catalog || [])].filter(app =>
    [app.name, app.id, app.description, app.image].some(value => value?.toLowerCase().includes(keyword)))
  return <div className="page">
    <section className="section-heading template-heading">
      <div><h1>{t("应用模板")}</h1><p>{catalog ? t("{0} 个模板", results.length) : error || t("正在加载目录…")}</p></div>
      <label className="search"><Search size={15}/><input type="search" aria-label={t("搜索应用模板")} placeholder={t("搜索应用、镜像或描述")} value={query} onChange={event => { setQuery(event.target.value); setLimit(48) }}/></label>
    </section>
    <div className="template-grid">
      {results.slice(0, limit).map(template => <article className="template-card" key={template.id ? `appstore/${template.id}` : template.name}>
        <div className="template-icon"><Container size={19}/></div>
        <div><h3>{template.name}</h3><p>{template.description}</p><code>{template.image || template.id}</code></div>
        <div className="template-actions">
          <button className="secondary-button" onClick={() => onSelect(template)}>{t("使用模板")} <ArrowUpRight size={14}/></button>
          {template.source && <a className="icon-button" href={template.source} target="_blank" rel="noreferrer" aria-label={t("查看 {0} 来源", template.name)} title={t("上游配置 · {0}", template.version)}><ArrowUpRight size={14}/></a>}
        </div>
      </article>)}
    </div>
    {catalog && !results.length && <div className="empty">{t("没有匹配的应用模板")}</div>}
    {results.length > limit && <button className="secondary-button template-more" onClick={() => setLimit(limit + 48)}>{t("显示更多")}</button>}
  </div>
}
function ComposeInfo({ open, openAgent, containers }) {
  const confirmAction = useConfirm()
  const [projects, setProjects] = useState(null), [busy, setBusy] = useState(''), [message, setMessage] = useState('')
  const [folderConfigs, setFolderConfigs] = useState([])
  const filePicker = useRef(null), folderPicker = useRef(null)
  useEffect(() => { api('/api/projects').then(data => setProjects(data.projects || [])).catch(e => { setProjects([]); setMessage(e.message) }) }, [])
  const action = async (name, operation) => {
    setBusy(`${name}:${operation}`); setMessage('')
    try { await api(`/api/projects/${encodeURIComponent(name)}/action`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ action: operation }) }); setMessage(t("{0} 已{1}", name, operation === 'update' ? t("更新") : operation === 'rollback' ? t("回滚") : operation === 'start' ? t("启动") : operation === 'stop' ? t("停止") : t("重启"))) }
    catch (e) { setMessage(e.message) } finally { setBusy('') }
  }
  const edit = async name => { setBusy(`${name}:edit`); try { open(await api(`/api/projects/${encodeURIComponent(name)}/config`)) } catch (e) { setMessage(e.message) } finally { setBusy('') } }
  const check = async (name, image) => { setBusy(`${name}:check`); setMessage(t("正在检查 Registry…")); try { const result = await api(`/api/images/check?image=${encodeURIComponent(image)}`); setMessage(result.updateAvailable ? t("{0} 有可用镜像更新", name) : t("{0} 已是最新镜像", name)) } catch (e) { setMessage(t("无法检查 {0}: {1}", image, e.message)) } finally { setBusy('') } }
  const deleteImport = async name => {
    if (!await confirmAction(t("删除已导入的项目配置 {0}？", name))) return
    setBusy(`${name}:delete`)
    setMessage('')
    try {
      await api(`/api/projects/${encodeURIComponent(name)}`, { method: 'DELETE' })
      setProjects(current => current.filter(project => project.name !== name))
      setMessage(t("已删除项目 {0}", name))
    } catch (e) { setMessage(e.message) }
    finally { setBusy('') }
  }
  const saveImport = async config => {
    const project = await api('/api/projects/import', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(config),
    })
    setProjects(current => [...(current || []).filter(item => item.name !== project.name), project].sort((a, b) => a.name.localeCompare(b.name)))
    return project
  }
  const importFile = async event => {
    const file = event.target.files?.[0]
    event.target.value = ''
    if (!file) return
    if (file.size > 3 * 1024 * 1024) { setMessage(t("导入文件不能超过 3 MiB")); return }
    setBusy('import')
    setMessage('')
    try {
      const text = await file.text()
      let config
      try { config = JSON.parse(text) } catch { config = null }
      if (!config || typeof config !== 'object' || typeof config.yaml !== 'string') {
        const name = composeImportName(file.name.replace(/\.(json|ya?ml)$/i, ''))
        config = { name, yaml: text, environment: '', override: '' }
      }
      if (!(await isComposeYAML(config.yaml))) throw new Error(t("所选文件不是可识别的 Docker Compose 配置"))
      const project = await saveImport({ name: config.name || 'imported-app', yaml: config.yaml, environment: config.environment || '', override: config.override || '' })
      setMessage(t("{0} 已导入，可从项目卡片部署", project.name))
    } catch (e) { setMessage(t("导入失败：{0}", e.message)) }
    finally { setBusy('') }
  }
  const importFolder = async event => {
    const files = Array.from(event.target.files || [])
    event.target.value = ''
    if (!files.length) return
    setBusy('import')
    setMessage('')
    setFolderConfigs([])
    try {
      const configs = await readComposeFolder(files)
      setFolderConfigs(configs.map(config => ({ ...config, selected: true })))
    } catch (e) { setMessage(t("导入失败：{0}", e.message)) }
    finally { setBusy('') }
  }
  const selectedConfigs = folderConfigs.filter(config => config.selected)
  const submitFolderConfigs = async event => {
    event.preventDefault()
    if (busy || !selectedConfigs.length) return
    setBusy('batch-import')
    setMessage(t("正在导入 {0} 个 Compose 项目…", selectedConfigs.length))
    try {
      const results = await importComposeBatch(selectedConfigs, saveImport)
      const imported = selectedConfigs.filter(config => results.get(config.filename)?.imported).length
      setFolderConfigs(configs => configs.flatMap(config => {
        const result = results.get(config.filename)
        return result?.imported ? [] : [{ ...config, error: result?.error ?? config.error }]
      }))
      setMessage(t("导入成功 {0} 个，失败 {1} 个", imported, selectedConfigs.length - imported))
    } finally { setBusy('') }
  }
  return <div className="page"><section className="section-heading"><div><p className="eyebrow">PROJECTS</p><h1>{t("Compose 项目")}</h1><p>{t("把多个容器作为一个应用管理，部署和更新更可控。")}</p></div><div className="compose-heading-actions"><button type="button" className="secondary-button" disabled={!!busy || projects === null} onClick={() => filePicker.current?.click()}><FileCode2 size={15}/>{t("导入配置")}</button><input ref={filePicker} type="file" accept=".json,.yaml,.yml,application/json" onChange={importFile}/><button type="button" className="secondary-button" disabled={!!busy || projects === null} title={t("读取文件夹根目录的 Compose 配置、.env 和 override")} onClick={() => folderPicker.current?.click()}><FileCode2 size={15}/>{t("导入文件夹")}</button><input ref={folderPicker} type="file" webkitdirectory="" onChange={importFolder}/><button className="secondary-button" onClick={openAgent}><WandSparkles size={15}/>{t("Agent 部署")}</button><button className="primary-button" onClick={() => open()}><FileCode2 size={15}/>{t("新建项目")}</button></div></section>{message && <div className="project-message" role="status">{message}</div>}{folderConfigs.length > 0 && <form className="compose-folder-choice panel" onSubmit={submitFolderConfigs}>
    <fieldset disabled={!!busy}>
      <legend>{t("选择要导入的 Compose 配置")}</legend>
      <div className="compose-folder-toolbar">
        <button type="button" className="secondary-button" onClick={() => setFolderConfigs(configs => configs.map(config => ({ ...config, selected: selectedConfigs.length !== configs.length })))}>
          {selectedConfigs.length === folderConfigs.length ? t("取消全选") : t("全选")}
        </button>
      </div>
      <ul className="compose-folder-list">
        {folderConfigs.map(config => <li key={config.filename}>
          <label><input type="checkbox" checked={config.selected} onChange={event => {
            const selected = event.target.checked
            setFolderConfigs(configs => configs.map(item => item.filename === config.filename ? { ...item, selected } : item))
          }}/><span>{config.filename}</span></label>
          {config.error && <p className="resource-error">{config.error}</p>}
        </li>)}
      </ul>
    </fieldset>
    <div className="compose-folder-toolbar">
      <button type="submit" className="primary-button" disabled={!!busy || !selectedConfigs.length}>{t("批量导入（{0}）", selectedConfigs.length)}</button>
      <button type="button" className="secondary-button" disabled={!!busy} onClick={() => setFolderConfigs([])}>{t("取消")}</button>
    </div>
  </form>}{projects?.length ? <div className="project-grid">{projects.map(project => { const imageLine = project.yaml.split('\n').find(line => line.includes('image:')) || ''; const image = imageLine.split('image:')[1]?.trim() || ''; const related = containers.filter(item => item.project === project.name); return <article className="project-card" key={project.name}><div className="project-title"><FileCode2 size={18}/><strong title={project.name}>{project.name}</strong></div><p>{t("最后更新")} {new Date(project.updatedAt).toLocaleString(language)}</p><code title={image || undefined}>{image || t("Compose 配置已保存")}</code><p className="project-relations">{project.importedOnly ? t("已导入，待部署") : related.length ? t("关联容器：{0}", related.map(item => item.name).join('、')) : t("当前没有关联容器")}</p><div className="project-actions"><button className="secondary-button" disabled={!!busy} onClick={() => edit(project.name)}>{project.importedOnly ? t("编辑并部署") : t("编辑")}</button>{!project.importedOnly && <><button className="secondary-button" disabled={!!busy} onClick={() => check(project.name, image)}>{t("检查更新")}</button><button className="secondary-button" disabled={!!busy} onClick={() => action(project.name, 'start')}>{t("启动")}</button><button className="secondary-button" disabled={!!busy} onClick={() => action(project.name, 'stop')}>{t("停止")}</button><button className="secondary-button" disabled={!!busy} onClick={() => action(project.name, 'update')}>{t("更新")}</button><button className="secondary-button" disabled={!!busy} onClick={() => action(project.name, 'rollback')}>{t("回滚")}</button></>}{project.importedOnly && <button className="secondary-button" disabled={!!busy} onClick={() => deleteImport(project.name)}>{t("删除")}</button>}<a className="secondary-button" href={`/api/projects/${encodeURIComponent(project.name)}/export`}>{t("导出")}</a></div></article>})}</div> : <div className="panel compose-empty"><FileCode2 size={25}/><h2>{projects === null ? t("读取项目中…") : t("还没有 Compose 项目")}</h2><p>{t("通过部署器启动第一个应用，配置会保存在 Dockdog 数据目录。")}</p><button className="secondary-button" onClick={openAgent}>{t("Agent 部署")} <ArrowUpRight size={14}/></button></div>}</div>
}
function DeployPage({ initial, close, done, openLauncher }) {
  const confirmAction = useConfirm()
  const [showYaml, setShowYaml] = useState(false)
  const [publishJobId, setPublishJobId] = useState(null)
  const [name, setName] = useState(initial.name), [yaml, setYaml] = useState(initial.yaml), [environment, setEnvironment] = useState(initial.environment || ''), [override, setOverride] = useState(initial.override || ''), [error, setError] = useState(''), [saving, setSaving] = useState(false), [job, setJob] = useState(null)
  useEffect(() => {
    if (!job || ['succeeded', 'failed'].includes(job.status)) return undefined
    let fallback
    let closed = false
    const apply = next => { if (closed) return; setJob(next); if (next.status === 'succeeded') setSaving(false); if (next.status === 'failed') { setSaving(false); setError(next.error || t("部署失败")) } }
    const stream = new EventSource(`/api/jobs/${job.id}/events`)
    stream.addEventListener('job', event => { try { apply(JSON.parse(event.data)) } catch {} })
    stream.onerror = () => { stream.close(); if (fallback) return; fallback = setInterval(async () => { try { apply(await api(`/api/jobs/${job.id}`)) } catch (e) { setError(e.message) } }, 1500) }
    return () => { closed = true; stream.close(); if (fallback) clearInterval(fallback) }
  }, [job?.id, job?.status])
  const readyToPublish = job?.status === 'succeeded' && publishJobId === job.id
  useEffect(() => {
    if (!readyToPublish) return undefined
    const controller = new AbortController()
    api(`/api/jobs/${encodeURIComponent(job.id)}?access=1`, { signal: controller.signal }).catch(() => null).then(result => {
      if (controller.signal.aborted) return
      openLauncher(deploymentPublicationDraft(job.project || name, result?.accessUrls || [], location.hostname))
    })
    return () => controller.abort()
  }, [readyToPublish, job?.id])
  const deploy = async () => {
    setSaving(true); setError('')
    try {
      const config = { name, yaml, environment, override }
      const preflight = await api('/api/compose/preflight', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(config) })
      if (preflight.portConflicts?.length) throw new Error(t("端口已被占用：{0}", preflight.portConflicts.join(', ')))
      const safety = preflight.safetyIssues?.length ? [t("安全提示（不会阻止手动部署）：\n{0}", preflight.safetyIssues.join('\n'))] : []
      const reasons = [...(preflight.projectExists ? [t("替换已保存项目 {0}", name)] : []), ...(preflight.bindMounts?.length ? [t("允许宿主机目录挂载：\n{0}", preflight.bindMounts.join('\n'))] : []), ...safety]
      const needsConfirm = preflight.requiresConfirmation || safety.length > 0
      const confirm = needsConfirm && await confirmAction(t("{0}\n\n确认继续部署？", reasons.join('\n\n')))
      if (needsConfirm && !confirm) { setSaving(false); return }
      const result = await api('/api/compose', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ ...config, replace: preflight.projectExists, confirm }) })
      const id = result.id || result.jobId
      setPublishJobId(null)
      setJob({ ...result, id })
    } catch (e) { setSaving(false); setError(e.message) }
  }
  const cancel = async () => { try { await api(`/api/jobs/${job.id}/cancel`, { method: 'POST' }); setError(t("正在取消部署并恢复原项目…")) } catch (e) { setError(e.message) } }
  return <div className="page deploy-page">
    <section className="deploy-heading"><div><p className="eyebrow">COMPOSE WORKSPACE</p><h1>{t("部署一个 NAS 应用")}</h1><p>{t("编辑 Compose 配置并部署到这台 NAS。")}</p></div><button className="secondary-button" onClick={close} disabled={saving || readyToPublish}><X size={15}/>{t("返回项目")}</button></section>
    {initial.templateSource && <p className="template-source"><a href={initial.templateSource} target="_blank" rel="noreferrer">{t("查看上游配置")} <ArrowUpRight size={13}/></a>{initial.templateExtras?.length > 0 && <span>{t("上游还提供")} {initial.templateExtras.join('、')}{t("，请检查部署是否依赖这些文件。")}</span>}</p>}
    <div className="deploy-form"><div className="deploy-name"><label htmlFor="project-name">{t("项目名称")}</label><input id="project-name" value={name} onChange={e => setName(e.target.value)} disabled={saving}/></div>
      <div className="compose-view-switch" role="group" aria-label={t("配置视图")}>
        <button type="button" className="secondary-button" aria-pressed={!showYaml} onClick={() => setShowYaml(false)}><Network size={15}/>{t("拓扑")}</button>
        <button type="button" className="secondary-button" aria-pressed={showYaml} onClick={() => setShowYaml(true)}><FileCode2 size={15}/>YAML</button>
      </div>
      {showYaml ? <><label className="deploy-yaml-label" htmlFor="compose-yaml">compose.yml</label><textarea id="compose-yaml" className="deploy-editor" value={yaml} onChange={e => setYaml(e.target.value)} spellCheck="false" disabled={saving}/></> : <Suspense fallback={<p role="status">{t("读取中")}</p>}>
        <ComposeTopology yaml={yaml} idPrefix="compose-service" onChange={setYaml} disabled={saving}/>
        {override.trim() && <details className="deploy-extra"><summary>{t("覆盖文件拓扑")}</summary><ComposeTopology yaml={override} idPrefix="override-service" onChange={setOverride} disabled={saving}/></details>}
      </Suspense>}
      <details className="deploy-extra" open={initial.templateSource && initial.environment ? true : undefined}><summary>{t("环境变量（.env）")}</summary><textarea aria-label={t("环境变量文件内容")} value={environment} onChange={e => setEnvironment(e.target.value)} placeholder={'APP_PORT=8080\nDB_PASSWORD=change-me'} spellCheck="false" disabled={saving}/></details>
      <details className="deploy-extra"><summary>{t("覆盖配置（compose.override.yml）")}</summary><textarea aria-label={t("Compose 覆盖文件内容")} value={override} onChange={e => setOverride(e.target.value)} placeholder={'services:\n  web:\n    environment:\n      LOG_LEVEL: debug'} spellCheck="false" disabled={saving}/></details>
      {error && <div className="form-error">{error}</div>}<div className="deploy-foot"><p><HardDrive size={15}/> {t("挂载目录数据会保留。建议将应用数据放在")} <code>/volume1/docker</code> {t("或")} <code>/share/Container</code>。</p><div className="deploy-submit-actions">
        <button className="primary-button" onClick={deploy} disabled={saving || readyToPublish}>{saving ? t("部署进行中…") : t("部署服务")} <ArrowUpRight size={15}/></button>
      </div></div>
    </div>
    {job && <section className={`deploy-job ${job.status === 'failed' ? 'failed' : job.status === 'succeeded' ? 'succeeded' : ''}`} aria-live="polite"><div className="deploy-job-head"><div><span className="deploy-job-label">{t("部署任务")}</span><strong>{job.step || t("等待执行")}</strong></div><span className="deploy-job-state">{job.status === 'succeeded' ? t("已完成") : job.status === 'failed' ? t("失败") : t("进行中")} · {(job.id || '').slice(0, 8)}</span>{saving && <button className="secondary-button" onClick={cancel}>{t("取消部署")}</button>}</div>{job.error && <p className="form-error" role="alert">{job.error}</p>}<pre className="deploy-job-logs">{job.logs?.trim() || t("正在等待 Compose 输出…")}</pre></section>}
    {job?.status === 'succeeded' && <div className="launcher-deploy-actions">
      <button className="primary-button" onClick={() => setPublishJobId(job.id)} disabled={saving || readyToPublish}><Plus size={15}/>{t("发布到应用导航")}</button>
      <button className="secondary-button" onClick={done} disabled={saving || readyToPublish}>{t("返回 Compose 项目")}</button>
    </div>}
  </div>
}
function LogsModal({ logs, close }) { return <Modal close={close}><div className="modal-title"><div><p className="eyebrow">LIVE LOGS</p><h2>{logs.name}</h2></div><button className="icon-button" onClick={close}><X size={17}/></button></div><pre className="log-view">{logs.body}</pre></Modal> }
function TerminalModal({ container, close }) {
  const [status, setStatus] = useState(t("连接中…")), [output, setOutput] = useState(''), [command, setCommand] = useState('')
  const socketRef = useRef(null)
  useEffect(() => {
    const scheme = location.protocol === 'https:' ? 'wss:' : 'ws:'
    const socket = new WebSocket(`${scheme}//${location.host}/api/containers/${encodeURIComponent(container.id)}/terminal`)
    socketRef.current = socket
    socket.onopen = () => setStatus(t("已连接"))
    socket.onmessage = event => setOutput(value => `${value}${event.data}`.slice(-65536))
    socket.onerror = () => setStatus(t("连接失败"))
    socket.onclose = () => setStatus(value => value === '连接失败' ? value : t("已断开"))
    return () => { socket.close(); socketRef.current = null }
  }, [container.id])
  const send = event => {
    event.preventDefault()
    const socket = socketRef.current
    if (!command.trim() || socket?.readyState !== WebSocket.OPEN) return
    socket.send(`${command}\n`)
    setOutput(value => `${value}$ ${command}\n`.slice(-65536))
    setCommand('')
  }
  return <Modal close={close}><div className="modal-title"><div><p className="eyebrow">CONTAINER COMMANDS</p><h2>{container.name}</h2><p>{status} {t("· /bin/sh · 按 Enter 执行一条命令")}</p></div><button className="icon-button" onClick={close} aria-label={t("关闭命令行")}><X size={17}/></button></div><pre className="terminal-view" aria-live="polite">{output || t("连接到容器 shell…")}</pre><form className="terminal-input" onSubmit={send}><span>$</span><input autoFocus value={command} onChange={event => setCommand(event.target.value)} placeholder={t("输入一条 shell 命令")} aria-label={t("Shell 命令")} disabled={status !== '已连接'} /><button className="icon-button" type="submit" title={t("执行命令")} aria-label={t("执行命令")} disabled={status !== '已连接' || !command.trim()}><ArrowUpRight size={16}/></button></form></Modal>
}
function Modal({ children, close }) { return <div className="modal-backdrop" onMouseDown={e => e.target === e.currentTarget && close()}><div className="modal">{children}</div></div> }

document.documentElement.lang = language
createRoot(document.getElementById('root')).render(<StrictMode><ConfirmProvider><App /></ConfirmProvider></StrictMode>)
