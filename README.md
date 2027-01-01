<p align="center">
  <img src="docs/assets/dockdog-logo.svg" alt="Dockdog 小狗徽章" width="168">
</p>

<h1 align="center">Dockdog</h1>

<p align="center"><strong>打开你的 NAS 应用，管理背后的容器。</strong></p>

<p align="center">
  <a href="https://github.com/xhongc/dockdog/stargazers"><img alt="GitHub stars" src="https://img.shields.io/github/stars/xhongc/dockdog?style=flat-square"></a>
  <a href="https://hub.docker.com/r/xhongc/dockdog"><img alt="Docker pulls" src="https://img.shields.io/docker/pulls/xhongc/dockdog?style=flat-square"></a>
  <img alt="双架构 amd64 / arm64" src="https://img.shields.io/badge/arch-amd64%20%7C%20arm64-blue?style=flat-square">
  <img alt="Go" src="https://img.shields.io/badge/backend-Go-00ADD8?style=flat-square">
</p>

<p align="center">
  <a href="README.en.md">English</a> · <a href="#30-秒部署">30 秒部署</a> · <a href="#界面预览">界面预览</a> · <a href="#agent-审批安全让-ai-管容器先过你这一关">Agent 审批安全</a> · <a href="#快速开始">完整文档</a>
</p>

Dockdog 是给 NAS 和家庭服务器用的自托管控制台。把音乐库、照片库和常用服务收藏在应用导航里；要部署新应用、查看容器日志或安排自动更新时，在同一个页面就能找到入口。不用再记一串端口号，也不用为改个配置 SSH 进 NAS。

> 当前为 `edge` 预览版，正式版发布后会提供 `latest` 与语义化版本标签。欢迎试用并提 Issue。

## 四合一：一个入口，管好整个 NAS

| 能力 | 做什么 |
| --- | --- |
| **应用导航** | 把常用应用放在首页：搜索、收藏、按用途分组，还能换上自己的背景 |
| **Docker 仪表盘** | 看哪些容器在运行、占用多少资源，遇到问题直接查看日志 |
| **模板部署 + 自动化** | 选模板调整端口和数据目录，部署前提示端口冲突与需确认的挂载；计划任务定期检查镜像更新、重启容器、加密备份数据 |
| **Agent Native** | 用自然语言交代任务：查日志、准备部署、安排更新；高风险操作先经你审批（见下） |

## 和现有工具比

| | Dockdog | Portainer | Dockge | 导航页类 |
| --- | --- | --- | --- | --- |
| 应用导航收藏 | ✅ | ❌ | ❌ | ✅ |
| 容器状态 / 日志 | ✅ | ✅ | 部分 | ❌ |
| Compose 模板部署 | ✅（带预检） | ✅ | ✅ | ❌ |
| 自动更新 / 备份计划 | ✅ | 部分 | ❌ | ❌ |
| AI 自然语言管理 + 审批 | ✅ | ❌ | ❌ | ❌ |
| 定位 | NAS 家庭用户，一个页面全搞定 | 专业运维，功能全但重 | 只管 Compose | 只收藏，不管容器 |

## 30 秒部署

需要 Docker Engine 和 Docker Compose。保存为 `compose.yaml`：

```yaml
services:
  dockdog:
    image: xhongc/dockdog:edge
    environment:
      DOCKDOG_PASSWORD: "请替换为随机长密码"
      DOCKDOG_DATA_DIR: /data
      DOCKDOG_STORAGE_PATH: /data
    ports:
      - "8080:8080"
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
      - /proc/net:/host-proc-net:ro
      - dockdog_data:/data
    restart: unless-stopped

volumes:
  dockdog_data:
```

```bash
docker compose up -d
```

打开 <http://localhost:8080> 即可。Docker socket 等价于宿主机管理权限，请只在可信内网使用，并在 NAS 反向代理上启用 HTTPS。Agent、加密备份等全部可选配置见下方[快速开始](#快速开始)的完整 Compose。

## Agent 审批安全：让 AI 管容器，先过你这一关

在任意管理页面打开底部的 Agent，用一句话交代任务。它能查日志、准备部署、安排更新——但**高风险操作不会直接执行**：

- **审批预览**：部署、删除、更新等高风险工具先生成影响预览，你点头才执行
- **危险配置硬拦截**：`privileged`、host 网络、挂载 `docker.sock` 等危险 Compose 设置在服务端预检时直接拒绝，不进审批、不部署
- **密钥脱敏**：密码与 Token 不写入运行记录、不发送给模型；需要密钥时用占位符在审批卡片里收集，只在内存中使用
- **审批权隔离**：外部 Agent 的 Token 能发起任务但不能自己审批

![Agent 查看容器详情](docs/screenshots/agent-conversation.png)

## 界面预览

![Dockdog 容器概览](docs/screenshots/container-overview.png)

| Agent 对话 | 镜像管理 |
| --- | --- |
| ![Agent 查看容器详情](docs/screenshots/agent-conversation.png) | ![镜像管理](docs/screenshots/image-management.png) |

| 自动化任务 | 设置 |
| --- | --- |
| ![自动化任务](docs/screenshots/automation.png) | ![Dockdog 设置](docs/screenshots/settings.png) |

## 快速开始

需要 Docker Engine 和 Docker Compose。Docker socket 等价于宿主机管理权限，请只在可信内网使用，并在 NAS 反向代理上启用 HTTPS。

将以下内容保存为 `compose.yaml`，无需下载源码或本地构建：

<details>
<summary>展开完整 compose.yaml（含 Agent / 备份等全部可选环境变量）</summary>


```yaml
services:
  dockdog:
    image: ${DOCKDOG_IMAGE:-xhongc/dockdog:edge}
    environment:
      DOCKDOG_PASSWORD: ${DOCKDOG_PASSWORD:?DOCKDOG_PASSWORD must be set}
      DOCKDOG_BACKUP_KEY: ${DOCKDOG_BACKUP_KEY:-}
      DOCKDOG_AI_MODEL: ${DOCKDOG_AI_MODEL:-}
      DOCKDOG_AI_BASE_URL: ${DOCKDOG_AI_BASE_URL:-}
      DOCKDOG_AI_API_KEY: ${DOCKDOG_AI_API_KEY:-}
      DOCKDOG_AGENT_TOKEN: ${DOCKDOG_AGENT_TOKEN:-}
      DOCKDOG_AGENT_APPROVAL_TOKEN: ${DOCKDOG_AGENT_APPROVAL_TOKEN:-}
      DOCKDOG_AGENT_YOLO: ${DOCKDOG_AGENT_YOLO:-}
      DOCKDOG_DATA_DIR: /data
      DOCKDOG_STORAGE_PATH: /data
    ports:
      - "8080:8080"
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
      - /proc/net:/host-proc-net:ro
      - dockdog_data:/data
    restart: unless-stopped

volumes:
  dockdog_data:
```

</details>

启动服务：

```bash
DOCKDOG_PASSWORD='change-this-password' docker compose up -d --pull always
```

打开 <http://localhost:8080>。`DOCKDOG_PASSWORD` 必须是随机长密码，建议通过 NAS Secret 或环境变量注入，不要提交到仓库。

### 使用发布镜像

Docker Hub 镜像为 `xhongc/dockdog`，同时提供 `ghcr.io/xhongc/dockdog` 镜像，均支持 `linux/amd64` 和 `linux/arm64`。

```bash
DOCKDOG_PASSWORD='change-this-password' docker compose up -d --pull always --no-build
```

上面的配置默认使用 Docker Hub 的 `edge` 标签。正式版本发布后，可通过 `DOCKDOG_IMAGE=xhongc/dockdog:0.2.0` 等版本标签固定版本；`latest` 仅在正式版本发布时生成。使用 GHCR 时设置 `DOCKDOG_IMAGE=ghcr.io/xhongc/dockdog:edge`。

发布规则：

- 推送到 `release`：发布 `edge` 和 `sha-<短提交号>`。
- 推送语义化版本标签（例如 `v0.2.0`）：发布 `0.2.0`、`0.2` 和 `latest`。
- 预发布标签（例如 `v0.3.0-rc.1`）：发布预发布版本，不更新 `latest`。
- 可在 Actions 的 **Publish image** 页面手动选择 `release` 或版本标签重新发布。

GHCR 发布使用仓库自带的 `GITHUB_TOKEN`，无需配置额外 Secret。仓库须允许 Actions 写入 Packages；首次发布后，在 GitHub Package 设置中将镜像可见性设为 Public，才能匿名拉取。Fork 会发布到自己的 `ghcr.io/<owner>/<repo>`，需相应修改 `DOCKDOG_IMAGE`。

### 同步发布到 Docker Hub

在 GitHub 仓库 **Settings → Secrets and variables → Actions** 中添加：

| 类型 | 名称 | 内容 |
| --- | --- | --- |
| Secret | `DOCKERHUB_USERNAME` | Docker Hub 用户名 |
| Secret | `DOCKERHUB_PASSWORD` | 有目标镜像仓库写入权限的 Docker Hub Access Token |
| Variable（可选） | `DOCKERHUB_IMAGE` | 完整镜像名称，例如 `yourname/dockdog`；默认 `<DOCKERHUB_USERNAME>/dockdog` |

配置完成后，在 Actions 中手动运行 **Publish image** 即可同步发布。两个仓库使用相同标签和双架构镜像，流程也会验证 Docker Hub 的两个架构均可拉取。未配置两个 Secret 时仅发布 GHCR；只配置一个时会提示配置错误。

将 Docker Hub 仓库设为 Public 后可匿名拉取，并可通过 `DOCKDOG_IMAGE=yourname/dockdog:edge` 使用该镜像。访问令牌应保存在 Secret 中，不要使用普通 Variable。

### 可选环境变量

| 变量 | 说明 |
| --- | --- |
| `DOCKDOG_DATA_DIR` | 数据目录，默认 `.dockdog`；Compose 部署默认使用容器内的 `/data` |
| `DOCKDOG_STORAGE_PATH` | 侧边栏显示容量的路径 |
| `DOCKDOG_BACKUP_KEY` | 为新建的卷和目录备份启用 AES-GCM 分块加密 |
| `DOCKDOG_AI_MODEL` | 首次启动时使用的 Agent 模型名称 |
| `DOCKDOG_AI_BASE_URL` | OpenAI 兼容 API 地址 |
| `DOCKDOG_AI_API_KEY` | Agent API Key 的默认值；也可在「设置 → Agent 模型」中填写并保存在服务端，页面保存的 Key 优先于此环境变量，且 Key 本身不会回显到页面 |
| `DOCKDOG_AGENT_TOKEN` | 外部 Agent 调用 `/api/agent/*` 的 Bearer Token，可发起运行和调用工具但不能审批；留空时只有已登录的浏览器会话可以访问 |
| `DOCKDOG_AGENT_APPROVAL_TOKEN` | 可选的独立审批令牌：只能查看运行记录和提交审批，不能发起运行或调用工具；请使用与 `DOCKDOG_AGENT_TOKEN` 不同的随机值 |
| `DOCKDOG_AGENT_YOLO` | 首次启动且尚未保存 Agent 设置时的默认 YOLO 模式：`1`/`true`/`yes`/`on` 开启后，高风险工具预览后自动执行、无需逐项审批（仍需用户新填密钥的调用除外）；页面保存过设置后以页面设置为准 |
| `DOCKDOG_AGENT_DEPLOY_WAIT_SECONDS` | `deploy_project` 等待部署完成的秒数，默认 `180`，限制在 10–600 |

Agent 示例：

```bash
DOCKDOG_PASSWORD='change-this-password' \
DOCKDOG_AI_MODEL=gpt-4o-mini \
DOCKDOG_AI_BASE_URL=https://api.openai.com/v1 \
DOCKDOG_AI_API_KEY='your-api-key' \
DOCKDOG_AGENT_TOKEN='agent-long-random-token' \
DOCKDOG_AGENT_APPROVAL_TOKEN='approval-long-random-token' \
docker compose up --build
```

## 数据与备份

Dockdog 使用 `DOCKDOG_DATA_DIR/dockdog.db` 保存 Compose 配置、任务状态、更新器设置、自动化计划和备份记录。Docker 容器、镜像、数据卷、网络及资源统计从 Docker 实时读取，不保存为数据库快照。

数据目录还包含 Compose 项目的工作目录、旧版 Agent 的 pigo session 和备份归档。Agent Native 的运行记录保存在 `dockdog.db` 的 `agent_runs` 表（只有脱敏后的参数和消息）；等待审批的原始参数仅存在于进程内存中，不会写入磁盘。完整迁移或灾难恢复时，请在停服务后归档整个 `/data`：

```bash
docker compose stop dockdog
mkdir -p /volume1/backup/dockdog
docker compose run --rm --no-deps -v /volume1/backup/dockdog:/backup --entrypoint sh dockdog -c 'tar -czf /backup/dockdog-data.tar.gz -C /data .'
docker compose start dockdog
```

恢复到新建或空的数据卷时保持服务停止，再执行：

```bash
docker compose stop dockdog
docker compose run --rm --no-deps -v /volume1/backup/dockdog:/backup --entrypoint sh dockdog -c 'tar -xzf /backup/dockdog-data.tar.gz -C /data'
docker compose start dockdog
```

不要将归档解压到含有新数据的卷中。使用加密备份时，必须同时保存原来的 `DOCKDOG_BACKUP_KEY`，否则无法恢复。

卷备份首次执行需要拉取 `busybox:1.36`。目录备份不会跟随符号链接，宿主机目录必须先以只读 bind mount 暴露给 Dockdog 容器。删除数据卷会永久删除卷内数据。

## Agent Native 架构

Dockdog 现在首先是一个可被模型和外部 Agent 驱动的 NAS Docker 控制面，Web 界面只是它的一种客户端。原“对话生成 Compose 草稿”的能力保留在兼容接口中，新的工作台与运行时不再依赖 pigo。

### 分层

| 层 | 代码位置 | 职责 |
| --- | --- | --- |
| 能力层（工具） | `agent_tools.go`、`internal/agent/registry.go` | 把容器、项目、资源、端口、自动化任务和部署能力注册为带 JSON Schema 的工具，每个工具声明 `risk` 与 `scope` |
| 编排层 | `internal/agent/runtime.go`、`internal/agent/model.go` | 调用 OpenAI 兼容的 `/chat/completions` function calling，循环执行“模型决策 → 工具调用 → 结果回填”，单次运行最多 8 个模型轮次 |
| 治理层 | `internal/agent/runtime.go`、`internal/agent/types.go` | 会话互斥、高风险工具审批暂停、参数脱敏、运行/步骤状态机、审计事件 |
| 持久化 | `internal/agent/store.go`、`store.go` | `agent_runs` 表保存运行、步骤、脱敏后的消息与待审批摘要；待审批原始参数只保存在进程内存中 |
| 接口层 | `agent_api.go` | `/api/agent/*` HTTP API 与 Agent 工作台前端 |
| 共享业务入口 | `compose_deploy.go` | HTTP `/api/compose` 与 `deploy_project` 工具共用 `beginComposeDeployment`，预检、端口冲突和回滚逻辑不会分叉 |

### 一次运行的流程

1. 客户端（Agent 工作台或外部 Agent）调用 `POST /api/agent/runs`，立即返回 `202` 和 `queued` 状态的运行记录，实际执行在后台进行。
2. 运行时把会话历史、系统提示以及调用方 `scope` 范围内的工具定义发给模型。
3. 模型返回 `tool_calls` 时，运行时逐个校验参数与权限：
   - 低风险工具（只读）直接执行，结果作为 `tool` 消息回填给模型。
   - 高风险工具先执行 `Inspect` 生成影响预览，不执行真实操作；整次运行进入 `awaiting_approval`，会话保持占用。
   - 工具不存在、参数非法、缺少权限或预览失败都会记为错误步骤并回填给模型，不会中断运行。
4. 等待审批时，客户端通过 `POST /api/agent/runs/{id}/approve` 提交每个待审批调用的决定。如果批准的调用参数里有 `DOCKDOG_SECRET_*` 占位符，请求还要在 `secrets` 字段为每个占位符提供值。批准的调用才真正执行（密钥在内存中替换进原始参数），拒绝的调用记为 `rejected` 并把拒绝结果告诉模型，然后继续模型循环。
5. 模型不再调用工具时，运行以 `completed` 结束并给出最终回复；模型调用失败、超过轮次上限或持久化失败则以 `failed` 结束。

运行状态：`queued`、`running`、`awaiting_approval`、`completed`、`failed`。步骤状态：`pending`、`completed`、`rejected`、`error`。

### 审批与安全语义

- 高风险工具（`risk=high`）默认不能由模型直接执行；HTTP 直接调用时必须显式带上 `"approved": true`，或在运行中经过人工审批。
- YOLO 模式默认关闭，可在 设置 → Agent 模型 中开启，或在首次启动且未保存设置时通过 `DOCKDOG_AGENT_YOLO`（`1`/`true`/`yes`/`on`）启用；保存过页面设置后以页面设置为准。开启后，新运行时的高风险工具仍先执行 `Inspect` 生成预览并记录步骤，随后自动执行，不再进入 `awaiting_approval`；仅当调用含有无法从项目沿用、需要用户新填写的 `DOCKDOG_SECRET_*` 占位符时才会暂停审批。密钥替换仍只在内存中完成，所有工具调用继续写入审计日志；`/api/agent/manifest` 会返回 `runtime.yolo`，直接调用工具时不再要求 `approved: true`。旧版 `/api/ai/*` 也会跳过逐项审批，但 `deploy_draft` 草稿含 `DOCKDOG_SECRET_*` 标记时仍要求审批以收集密码。
- 审批权与发起权隔离：`DOCKDOG_AGENT_TOKEN` 可以发起运行和调用工具，但不能审批，`POST /api/agent/runs/{id}/approve` 会返回 `403` 并带 `"approvalRequired": true`；只有已登录的浏览器会话或独立配置的 `DOCKDOG_AGENT_APPROVAL_TOKEN` 可以审批，后者只能调用 `GET /api/agent/manifest`、`GET /api/agent/runs`、`GET /api/agent/runs/{id}` 和 `POST /api/agent/runs/{id}/approve`，不能发起运行或调用工具。两个环境变量取值相同时只按 `DOCKDOG_AGENT_TOKEN` 处理，仍然不能审批。
- 危险 Compose 配置硬拦截：Agent 的 `preflight_compose` 与 `deploy_project` 在服务端预检时解析归一化后的配置（覆盖 override、锚点和短语法），检查 `privileged`、`network_mode` / `pid` / `ipc` / `uts` / `userns_mode` / `cgroup` 使用 `host`、危险 `cap_add`（`ALL`、`SYS_ADMIN`、`SYS_MODULE`、`SYS_PTRACE`、`SYS_RAWIO`、`DAC_READ_SEARCH`）、`security_opt` 含 `unconfined` 或 `label:disable`、`devices` 设备映射，以及挂载 `docker.sock` / `podman.sock` / `containerd.sock`。命中时 `preflight_compose` 返回 `safetyIssues`，`deploy_project` 直接返回错误供模型修正（`beginComposeDeployment` 返回 `422` 与 `safetyIssues`），不会进入审批或部署。手动在 Compose 编辑器部署不受限制：`/api/compose` 不强制拦截，`/api/compose/preflight` 只返回 `safetyIssues`，部署前以确认提示告知。
- 工具参数在写入运行记录、步骤和消息前统一脱敏：`password`、`apiKey`、`token` 等键的值，以及 `.env` 和 Compose 中的密码类变量，都会替换为 `[已隐藏]`；唯一的例外是 `DOCKDOG_SECRET_<大写名称>` 占位符，它会原样保留，用于告诉审批卡片需要收集哪些密钥。
- 待审批调用的原始参数只存在于 `Runtime` 内存中；`agent_runs`、步骤和消息里只有脱敏后的参数。审批时用户在浏览器中填写的密钥值同样只在进程内存中用于本次执行：不写入数据库、不进入消息和步骤、不发送给模型，执行结束后即丢弃。
- 更新已有项目时沿用密钥：仅当 `deploy_project` 的 `replace` 为 `true`、新 `.env` 中某行为 `KEY=DOCKDOG_SECRET_<KEY>`（占位符名与变量名的大写形式一致，例如 `DB_PASSWORD=DOCKDOG_SECRET_DB_PASSWORD`），且该项目已保存的 `.env` 中同名变量有真实值时，服务端才会沿用旧值。沿用的值不列出、不落库、不发送给模型，只在审批通过后于进程内存中替换；待审批调用只在 `reusedSecrets` 中列出占位符名称（不含值），审批卡片显示“将沿用项目当前保存的密钥”。更换密钥值或新增密钥时，模型需使用不同的占位符名（如 `DB_PASSWORD=DOCKDOG_SECRET_DB_PASSWORD_NEW`），仍由用户在审批卡片填写。
- 卸载项目：`remove_project` 先执行 `docker compose down --remove-orphans`，成功后删除 Dockdog 中保存的项目配置，以及 Dockdog 写入的 `compose.yml`、`compose.override.yml` 和 `.env`；宿主机目录挂载和相对路径挂载的数据不会删除，目录中还有其他文件时保留目录。`removeVolumes` 默认 `false`，此时 Compose 声明的命名卷和容器匿名卷都保留；设为 `true` 时追加 `-v` 删除这些卷，卷内数据不可恢复。
- 进程重启后旧的待审批请求失效（`Approve` 返回 `409` 且带 `"expired": true`）；启动时 `FailInterrupted` 会把未结束的运行标记为 `failed`，不会留下永远“执行中”的记录。
- 模型只能使用调用方 `scope` 内的工具：`read`（查询与预检）、`operate`（容器与项目操作）、`deploy`（部署项目）。浏览器登录会话拥有全部 scope，发给模型的工具列表同样按 scope 过滤。
- 每次工具调用通过 `OnInvoke` 钩子写入现有审计日志（`agent.tool.completed` / `agent.tool.error`）。
- Agent 不会读取或回显 `DOCKDOG_AI_API_KEY`、`DOCKDOG_PASSWORD`、`DOCKDOG_AGENT_TOKEN`；部署类工具要求模型在需要密码或密钥的位置写 `DOCKDOG_SECRET_<大写名称>` 占位符，审批卡片会为每个占位符渲染密码输入框，用户无需离开对话去编辑器补全。

### 工具清单

| 工具 | 说明 | 风险 | scope |
| --- | --- | --- | --- |
| `system_status` | Docker 与主机状态概览 | 低 | read |
| `list_containers` | 列出容器及状态、镜像、端口 | 低 | read |
| `get_container_details` | 查看单个容器详情 | 低 | read |
| `get_container_logs` | 读取容器日志（截断） | 低 | read |
| `list_projects` | 列出已管理的 Compose 项目 | 低 | read |
| `get_project` | 查看项目配置与状态；敏感值以 `[已隐藏]` 返回，修改项目前据此保留不需要改动的部分 | 低 | read |
| `list_resources` | 列出镜像、数据卷、网络 | 低 | read |
| `list_ports` | 查看端口占用与预约 | 低 | read |
| `list_automation` | 列出自动化任务与备份计划 | 低 | read |
| `get_job` | 查询后台任务进度；已完成的部署任务附带访问地址 | 低 | read |
| `preflight_compose` | 校验 Compose、`.env`、override、端口与挂载，并返回 Agent 不允许部署的高风险设置 `safetyIssues`；不修改系统 | 低 | read |
| `deploy_project` | 启动 Compose 部署任务并等待完成（默认 180 秒），返回部署状态和访问地址 `accessUrls`；含危险设置时直接拒绝（错误中含 `safetyIssues`）；可替换已有项目，不需修改的密钥按占位符自动沿用 | 高（需审批） | deploy |
| `manage_project` | 启动、停止、重启、更新、回滚项目 | 高（需审批） | operate |
| `remove_project` | 停止并删除项目的全部容器，删除 Dockdog 中保存的项目配置；`removeVolumes` 为 `true` 时同时删除声明的命名卷和匿名卷 | 高（需审批） | operate |
| `manage_container` | 启动、停止、重启、暂停、继续、强制终止、删除容器 | 高（需审批） | operate |

完整的参数 JSON Schema 以运行中实例为准：`GET /api/agent/manifest` 或 `GET /api/agent/tools`。

### Agent 工作台

从页面底部的 Agent 输入栏展开会话。回复中可以查看工具执行步骤、变更预览和审批卡片，面板菜单提供历史会话和能力目录。审批所需的密钥可在卡片中填写，更新项目时也可以沿用已经保存的密钥。首次使用可在「设置 → Agent 模型」中完成配置。

模型名称和地址来自设置页或环境变量 `DOCKDOG_AI_MODEL`、`DOCKDOG_AI_BASE_URL`；API Key 可在设置页填写（保存在服务端，页面只显示是否已配置，可随时清除），未保存时回退到服务端环境变量 `DOCKDOG_AI_API_KEY`。旧的“Agent 部署”表单对话已不再是默认入口。

### 兼容说明

- 旧的 `/api/ai/chat`、`/api/ai/sessions` 等 pigo 对话接口和 `DOCKDOG_DATA_DIR/agent-runtime` 下的 pigo session 仍然可用，供旧客户端使用；镜像继续内置 pigo v0.5.6，但新的运行时、工作台和外部 Agent 接口不依赖 pigo。
- 原有的 `/api/compose`、容器与项目操作接口保持不变；新增的 Agent API 全部位于 `/api/agent/` 前缀下。

## Agent API

所有 `/api/agent/*` 接口返回 JSON 并带 `Cache-Control: no-store`。鉴权方式二选一：

- 浏览器登录后的会话 Cookie（拥有全部 scope，可以审批）。
- `Authorization: Bearer <DOCKDOG_AGENT_TOKEN>`：仅对 `/api/agent/*` 生效，scope 为 read / operate / deploy，不能访问其他管理接口，也不能审批（`/approve` 返回 `403` 和 `"approvalRequired": true`）。
- `Authorization: Bearer <DOCKDOG_AGENT_APPROVAL_TOKEN>`（可选）：只能查看 manifest、运行列表与单个运行，以及提交审批；不能发起运行、调用工具或访问其他接口（返回 `403`）。

未提供或凭据错误返回 `401`，并附带 `WWW-Authenticate: Bearer realm="dockdog-agent"`。`DOCKDOG_AGENT_TOKEN` 为空时只能通过浏览器会话访问；未配置 `DOCKDOG_AGENT_APPROVAL_TOKEN` 时只有浏览器会话可以审批。请为两个令牌使用不同的足够长的随机值并妥善保管；如果填成相同的值，服务端只授予 Agent 令牌权限，仍然不能审批。

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/agent/manifest` | 协议版本、鉴权状态（含 `agentTokenCanApprove: false` 与是否配置 `approvalToken`）、模型配置状态、端点说明和工具 JSON Schema |
| GET | `/api/agent/tools` | 工具列表（当前凭据 scope 内） |
| POST | `/api/agent/tools/{name}/invoke` | 直接调用一个工具，不经过模型 |
| POST | `/api/agent/runs` | 发起一次 Agent 运行，立即返回 `202` |
| GET | `/api/agent/runs?sessionId=&limit=` | 列出最近的运行；带 `sessionId` 时按时间升序返回该会话 |
| GET | `/api/agent/runs/{id}` | 查询单次运行的状态、步骤、待审批调用与最终回复 |
| POST | `/api/agent/runs/{id}/approve` | 提交待审批调用的决定（及所需密钥）并继续运行 |

### 1. 查看 manifest

```bash
curl -s http://localhost:8080/api/agent/manifest \
  -H "Authorization: Bearer $DOCKDOG_AGENT_TOKEN" \
  | jq '{agentProtocol, auth, runtime, tools: [.tools[].name]}'
```

### 2. 直接调用低风险工具

```bash
curl -s http://localhost:8080/api/agent/tools/system_status/invoke \
  -H "Authorization: Bearer $DOCKDOG_AGENT_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"arguments":{}}'
# {"ok":true,"tool":"system_status","result":{...}}
```

### 3. 高风险工具：先看预览，再批准执行

不带 `approved` 调用高风险工具不会执行任何操作，而是返回 `409` 和影响预览：

```bash
curl -s -i http://localhost:8080/api/agent/tools/manage_project/invoke \
  -H "Authorization: Bearer $DOCKDOG_AGENT_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"arguments":{"name":"music_tag_web","action":"restart"}}'
# HTTP/1.1 409 Conflict
# {"requiresApproval":true,"tool":{...},"preview":{"name":"music_tag_web","action":"restart","impact":"..."}}
```

确认预览无误后显式批准：

```bash
curl -s http://localhost:8080/api/agent/tools/manage_project/invoke \
  -H "Authorization: Bearer $DOCKDOG_AGENT_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"arguments":{"name":"music_tag_web","action":"restart"},"approved":true}'
# {"ok":true,"tool":"manage_project","result":{"ok":true,"name":"music_tag_web","action":"restart"}}
```

错误状态：参数不合法 `400`；工具不存在 `404`；预览失败（例如端口冲突、项目不存在）`422`，此时 `requiresApproval` 为 `false`；执行失败 `502`。

### 4. 发起一次对话式运行

```bash
curl -s http://localhost:8080/api/agent/runs \
  -H "Authorization: Bearer $DOCKDOG_AGENT_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"message":"检查哪些容器没有在运行，并告诉我原因"}'
# HTTP/1.1 202 Accepted
# {"run":{"id":"...","sessionId":"...","status":"queued","prompt":"...","steps":[]}}
```

`message` 最长 8000 个字符。同一个 `sessionId` 同时只能有一次运行，再次提交返回 `409`；把返回的 `sessionId` 带到下一次提交即可延续上下文。模型未配置时返回 `503`。

### 5. 轮询运行状态

```bash
curl -s http://localhost:8080/api/agent/runs/<runId> \
  -H "Authorization: Bearer $DOCKDOG_AGENT_TOKEN" \
  | jq '.run | {status, steps: [.steps[] | {name, status}], pending, reply, error}'
```

- `queued` / `running`：继续轮询。
- `completed`：查看 `reply` 与各步骤结果。部署类运行的工具结果包含 `status` 和从 Compose 固定 TCP 发布端口推导的 `accessUrls`；若等待超时仍在进行，则返回 `pending: true` 和 `jobId`，可稍后用 `get_job` 或 Compose 项目页查看。
- `failed`：查看 `error`。
- `awaiting_approval`：`pending` 中每个调用都有 `id`、`name`、`title`、`risk`、脱敏后的 `arguments`、`preview`，以及需要用户填写的密钥占位符列表 `secrets`（没有时省略），需要逐项决定。

### 6. 审批并继续

```bash
curl -s http://localhost:8080/api/agent/runs/<runId>/approve \
  -H "Authorization: Bearer $DOCKDOG_AGENT_APPROVAL_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"decisions":{"<callId>":true},"secrets":{"<callId>":{"DOCKDOG_SECRET_DB_PASSWORD":"<secret-value>"}}}'
# HTTP/1.1 202 Accepted
# {"run":{"id":"...","status":"queued",...}}
```

`decisions` 必须覆盖本次所有待审批调用（`true` 批准，`false` 拒绝），否则返回 `400`。被批准调用的参数（原始参数保存在服务进程内存中）如果含有 `DOCKDOG_SECRET_*` 占位符，`secrets` 必须为每个占位符提供非空值，缺失或为空同样返回 `400`；密钥名称只能是 `DOCKDOG_SECRET_[A-Z0-9_]+`，单个值最长 8192 字节，请求体上限 64 KB。被拒绝的调用不需要提供密钥。密钥只在内存中替换进原始参数后执行，不写入记录，也不会发给模型。批准后运行重新进入 `queued`，继续轮询 `GET /api/agent/runs/<runId>` 获取执行结果。运行不在等待审批时返回 `409`；进程重启导致审批失效时返回 `409` 且带 `"expired": true`，需要重新发起任务。审批只能使用浏览器会话 Cookie 或 `DOCKDOG_AGENT_APPROVAL_TOKEN`；用 `DOCKDOG_AGENT_TOKEN` 调用该接口会返回 `403` 和 `"approvalRequired": true`。

### 7. 查看会话历史

```bash
curl -s "http://localhost:8080/api/agent/runs?sessionId=<sessionId>&limit=20" \
  -H "Authorization: Bearer $DOCKDOG_AGENT_TOKEN" \
  | jq '.runs[] | {id, status, prompt, reply, updatedAt}'
```

列表接口只返回运行摘要（不含内部模型消息）；`limit` 默认 30，最大 100。

## 本地开发

```bash
npm install
npm run build
DOCKDOG_PASSWORD='change-this-password' go run .
```

React 源码位于 `frontend/`，构建结果写入 `web/` 并由 Go 嵌入提供。运行测试和检查：

```bash
go test ./...
go vet ./...
node --test frontend/src/agentDraft.test.js
```

## NAS 使用建议

- 将 `/volume1/docker`、`/share/Container` 等 NAS 路径写入 Compose 挂载配置。
- 备份宿主机目录前，先添加只读挂载，例如 `/volume1/media:/backup-sources/media:ro`。
- Dockdog 只删除容器，不会自动删除挂载目录；应用数据需要单独备份。
- 当前为单管理员模型，登录会话默认 24 小时过期。

## 贡献与许可

欢迎提交 Issue 和 Pull Request。提交前请运行 CI 中的 Go、前端和 Compose 检查。

Dockdog 的设计研究参考了 [Arcane](https://github.com/getarcaneapp/arcane)，相关归属和许可信息见 [ATTRIBUTION.md](ATTRIBUTION.md)。

## 端到端测试

E2E 使用真实编译的 Dockdog 二进制、隔离的临时数据目录、假 Docker CLI 和本地假 OpenAI 服务，不会操作宿主机 Docker 或发送真实模型请求。首次运行需安装 Playwright 及 Chrome：

```bash
npx playwright install chrome
npm run test:e2e
```

可用 `E2E_CHANNEL=chromium` 切换浏览器通道；`E2E_SKIP_WEB_BUILD=1` 可跳过 E2E 启动时的前端构建。

## Star 与反馈

Dockdog 还在冷启动阶段，你的每一个 Star、每一次试用反馈都很重要：

- ⭐ 觉得有用，点个 Star 让更多 NAS 用户看到它
- 🐛 遇到问题或有功能建议，欢迎提 [Issue](https://github.com/xhongc/dockdog/issues)
- 🔀 欢迎 Pull Request，提交前请运行 CI 中的 Go、前端和 Compose 检查
