# Dockdog

一个面向 NAS 的 Docker 管理控制台：查看和操作容器、镜像、数据卷、网络与 Compose 项目。

## 启动

```bash
DOCKDOG_PASSWORD='change-this-password' docker compose up --build
```

打开 http://localhost:8080。容器通过 `/var/run/docker.sock` 管理宿主机 Docker Engine。

`docker-compose.yml` 会拒绝空密码启动。请使用随机长密码，并通过 NAS 的 Secret/环境变量管理，不要把密码提交到仓库。

镜像页支持查看本地镜像和异步拉取；卷与网络页支持查看并删除未被 Docker 使用的资源。端口管理页扫描只读挂载的宿主机 `/proc/net` 并合并 Docker 发布端口，支持筛选、备注、范围配置和预约；未挂载时只显示 Dockdog 网络命名空间内的监听。预约用于 Compose 部署冲突检查，不会锁定操作系统端口。删除数据卷会永久删除卷内数据。

Compose 项目配置和 Dockdog 元数据保存在 `DOCKDOG_DATA_DIR/dockdog.db` SQLite 数据库中（默认目录 `.dockdog`）。首次启动会导入旧版 `projects/*.yml`、回滚 `.bak`、`jobs.json` 和 `updater.json`；源文件会保留作迁移备份。数据库包含 `projects`（配置与上一版回滚内容）、`jobs`（任务状态与最近 64 KB 日志）、`app_state`（更新器设置、历史及自动化计划）和 `volume_backups`（备份记录）。旧版全局镜像更新设置会迁移为计划任务。自动化支持镜像更新、定时重启容器、Docker 数据卷备份和文件系统目录备份。备份以只读方式打包选中的卷或容器内可见的绝对目录，校验归档后存入 `DOCKDOG_DATA_DIR/backups`，可在自动化页面下载；数据卷备份首次执行需要 Docker 拉取 `busybox:1.36`。新建备份任务默认每个目标保留 7 份，可设为 1–100 份或留空保留全部；成功生成并校验新归档后，系统会滚动删除超额的最早备份。升级前已存在且未设置保留份数的任务会继续保留全部历史备份。目录备份不会跟随符号链接，宿主机目录必须先以只读 bind mount 暴露给 Dockdog 容器。Docker 容器、镜像、数据卷、网络及资源统计仍从 Docker 实时读取，不做数据库快照。NAS 上也可以通过 `DOCKDOG_DATA_DIR` 和 `DOCKDOG_STORAGE_PATH` 指向实际数据目录。

Compose 项目支持独立 `.env` 和 `compose.override.yml`，它们随项目配置一起保存、部署与回滚。项目页支持导入 YAML/JSON、导出完整 JSON 配置并查看关联容器。备份记录支持校验后恢复；目录恢复需要指定一个已存在的空目录，卷恢复会覆盖归档中同名文件但不会删除卷内其他文件。

设置 `DOCKDOG_BACKUP_KEY` 后，新建的卷与目录备份会使用 AES-GCM 分块加密；不设置时继续生成普通 `.tar.gz`。请使用随机且长期保存的密钥，并将密钥保存在安全的独立位置。丢失密钥后，已加密备份无法恢复。示例：`export DOCKDOG_BACKUP_KEY="$(openssl rand -hex 32)"`，重启服务时必须重新提供同一个值。

## Agent 部署

在「设置 → Agent 模型」填写模型名称和 OpenAI 兼容 API 地址，保存后立即用于新对话。`DOCKDOG_AI_MODEL` 和 `DOCKDOG_AI_BASE_URL` 仍可提供首次启动默认值，页面保存的设置优先并保存在 Dockdog 数据库中。API Key 仍由服务端环境变量 `DOCKDOG_AI_API_KEY` 提供，不会出现在页面中。随后可从侧边栏或 Compose 项目页进入 Agent 部署。通过对话描述应用，Agent 会按需展示带有「怎么填、为什么」说明的表单；生成的 Compose 草稿可继续对话修改，再进入编辑器审阅。密码表单值保留在当前浏览器页面，不发送给模型；进入编辑器时才写入 `.env`。不要在普通对话中输入密码。Agent 对话使用 pigo session，session 文件保存在 `DOCKDOG_DATA_DIR/agent-runtime`，刷新当前浏览器标签后可继续会话。Docker 镜像内置 pigo v0.5.6；本地开发需自行安装 `pigo` 到 `PATH`。pigo 的文件和命令工具已禁用；部署仍需经过 Compose 预检和人工确认。使用本地 Ollama 时，模型地址需从 Dockdog 容器可达。

例如：`DOCKDOG_AI_MODEL=gpt-4o-mini DOCKDOG_AI_BASE_URL=https://api.openai.com/v1 DOCKDOG_AI_API_KEY=... docker compose up --build`。

## 本地开发

```bash
npm install
npm run build
go run .
```

需要本机已安装并运行 Docker CLI/Engine。React 源码位于 `frontend/`，构建结果会写入 `web/` 并由 Go 嵌入提供。

## NAS 使用建议

- 将 `/volume1/docker`、`/share/Container` 等 NAS 数据目录写入 Compose 的挂载配置。
- 备份宿主机目录时，先给 Dockdog 服务添加只读挂载，例如 `/volume1/media:/backup-sources/media:ro`，再在自动化任务中填写 `/backup-sources/media`。
- 部署器会先让 Docker Compose 解析配置、检查已占用端口，并对宿主机目录挂载和替换已有项目要求确认。
- Dockdog 只删除容器，不自动删除挂载目录，应用数据需要单独备份。

Dockdog 当前是单管理员模型：密码通过 `DOCKDOG_PASSWORD` 注入，登录会话默认 24 小时过期。Docker socket 等价于宿主机管理权限，请只绑定到可信内网，并在 NAS 反向代理上启用 HTTPS。

部署接口会立即返回任务 ID，Compose 会在后台执行；前端优先通过 `/api/jobs/{id}/events` 接收实时状态，断线时回退到 `/api/jobs/{id}` 查询。部署成功前会检查服务状态和健康检查；任务保存在 SQLite 中，服务重启后未完成任务会明确标记为中断，不会伪装成仍在运行。每个 Compose 项目的配置工作目录位于数据目录下并持续保留，以确保相对挂载路径稳定。
