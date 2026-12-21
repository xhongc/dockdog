# Dockdog

一个面向 NAS 的 Docker 管理控制台。Dockdog 将容器、Compose 项目、镜像、数据卷、网络、端口和自动化任务集中到一个轻量 Web 界面中，并支持用 Agent 生成可审阅的 Compose 草稿。

[English](README.en.md)

## 界面预览

### 浅色主题

| Compose 项目 | Agent 部署 |
| --- | --- |
| ![Compose 项目页面](docs/screenshots/compose-projects.png) | ![Agent 部署页面](docs/screenshots/agent-deployment.png) |

### 暗色主题

| Compose 项目 | Agent 部署 |
| --- | --- |
| ![Compose 项目暗色主题](docs/screenshots/compose-projects-dark.png) | ![Agent 部署暗色主题](docs/screenshots/agent-deployment-dark.png) |

## 功能

- 查看容器状态、资源统计、镜像、数据卷和网络
- 创建、编辑、导入、导出、部署和回滚 Compose 项目
- 在部署前校验 Compose 配置、端口冲突、健康检查和宿主机目录挂载
- 管理端口占用与预约，辅助发现 Compose 部署冲突
- 异步镜像拉取、容器日志和容器内终端
- 定时镜像更新、容器重启、Docker 数据卷备份和目录备份
- 可选的 OpenAI 兼容 Agent，用对话生成 Compose 草稿
- 应用导航页，可集中保存 NAS 服务入口

## 快速开始

需要 Docker Engine 和 Docker Compose。Docker socket 等价于宿主机管理权限，请只在可信内网使用，并在 NAS 反向代理上启用 HTTPS。

将以下内容保存为 `compose.yaml`，无需下载源码或本地构建：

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
| `DOCKDOG_AI_API_KEY` | Agent 服务端 API Key，不会显示在页面中 |

Agent 示例：

```bash
DOCKDOG_PASSWORD='change-this-password' \
DOCKDOG_AI_MODEL=gpt-4o-mini \
DOCKDOG_AI_BASE_URL=https://api.openai.com/v1 \
DOCKDOG_AI_API_KEY='your-api-key' \
docker compose up --build
```

## 数据与备份

Dockdog 使用 `DOCKDOG_DATA_DIR/dockdog.db` 保存 Compose 配置、任务状态、更新器设置、自动化计划和备份记录。Docker 容器、镜像、数据卷、网络及资源统计从 Docker 实时读取，不保存为数据库快照。

数据目录还包含 Compose 项目的工作目录、Agent session 和备份归档。完整迁移或灾难恢复时，请在停服务后归档整个 `/data`：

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

## Agent 部署

在“设置 → Agent 模型”中填写模型名称和 OpenAI 兼容 API 地址，或使用上面的环境变量提供默认值。Agent 会根据对话收集必要信息，生成 Compose、`.env` 和 `compose.override.yml` 草稿；草稿必须经过编辑器审阅和 Compose 预检后才能部署。

密码字段只保留在当前浏览器页面，进入编辑器时才写入 `.env`，不要在普通对话中输入密码。Agent 使用 pigo session，session 文件保存在 `DOCKDOG_DATA_DIR/agent-runtime`；Docker 镜像已内置 pigo v0.5.6。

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
