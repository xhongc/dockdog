// Agent 运行事件的纯 reducer：把 SSE 事件流折叠成可渲染的状态。
export function createAgentRunState() {
  return { status: 'running', text: '', trace: [], fields: [], draft: null, approval: null, error: '', done: false }
}

function parseMaybeJSON(value) {
  if (value == null || value === '') return null
  if (typeof value === 'object') return value
  try { return JSON.parse(value) } catch { return String(value) }
}

export function applyAgentEvent(state, event) {
  const next = { ...state, trace: [...state.trace] }
  switch (event.type) {
    case 'status':
      next.status = event.text || 'thinking'
      break
    case 'text_delta':
      next.text += event.text || ''
      break
    case 'tool_call':
      next.trace.push({ id: event.toolCallId, name: event.name, args: parseMaybeJSON(event.args), ok: null, result: null })
      break
    case 'tool_result': {
      for (let index = next.trace.length - 1; index >= 0; index--) {
        if (next.trace[index].id === event.toolCallId) {
          next.trace[index] = { ...next.trace[index], ok: event.ok !== false, result: parseMaybeJSON(event.result) }
          break
        }
      }
      break
    }
    case 'draft':
      next.draft = event.draft
      break
    case 'fields':
      next.fields = event.fields || []
      break
    case 'approval':
      next.approval = event.approval
      break
    case 'error':
      next.error = event.text || 'Agent 执行失败'
      break
    case 'done':
      next.done = true
      next.status = event.status || 'done'
      break
  }
  return next
}

// summarizeToolArgs 给轨迹条目一个简短摘要。
export function summarizeToolArgs(args) {
  if (!args || typeof args !== 'object') return ''
  if (typeof args.name === 'string' && args.name) return args.name
  if (typeof args.id === 'string' && args.id) return args.id
  if (typeof args.image === 'string' && args.image) return args.image
  return ''
}

const agentToolLabels = {
  list_containers: '查看容器',
  list_images: '查看镜像',
  list_volumes: '查看数据卷',
  list_networks: '查看网络',
  list_ports: '检查端口占用',
  inspect_container: '查看容器详情',
  list_projects: '查看项目',
  get_project: '读取项目配置',
  check_image_update: '检查镜像更新',
  preflight_compose: '预检 Compose 配置',
  save_draft: '保存草稿',
  deploy_draft: '部署草稿',
  project_action: '项目操作',
  ask_user: '询问用户',
}

export function agentToolLabel(name) {
  return agentToolLabels[name] || name
}
