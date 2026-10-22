# Dockdog

一个面向 NAS 的 Docker 管理控制台：查看和操作容器、镜像、数据卷、网络与 Compose 项目。

## 启动

```bash
DOCKDOG_PASSWORD='change-this-password' docker compose up --build
```

打开 http://localhost:8080。容器通过 `/var/run/docker.sock` 管理宿主机 Docker Engine。

`docker-compose.yml` 会拒绝空密码启动。请使用随机长密码，并通过 NAS 的 Secret/环境变量管理，不要把密码提交到仓库。

镜像页支持查看本地镜像和异步拉取；卷与网络页支持查看并删除未被 Docker 使用的资源。删除数据卷会永久删除卷内数据。

Compose 项目配置和 Dockdog 元数据保存在 `dockdog_data` 卷中；NAS 上也可以通过 `DOCKDOG_DATA_DIR` 和 `DOCKDOG_STORAGE_PATH` 指向实际数据目录。

## 本地开发

```bash
npm install
npm run build
go run .
```

需要本机已安装并运行 Docker CLI/Engine。React 源码位于 `frontend/`，构建结果会写入 `web/` 并由 Go 嵌入提供。

## NAS 使用建议

- 将 `/volume1/docker`、`/share/Container` 等 NAS 数据目录写入 Compose 的挂载配置。
- 先在部署器确认宿主机端口没有被占用，再启动应用。
- Dockdog 只删除容器，不自动删除挂载目录，应用数据需要单独备份。

Dockdog 当前是单管理员模型：密码通过 `DOCKDOG_PASSWORD` 注入，登录会话默认 24 小时过期。Docker socket 等价于宿主机管理权限，请只绑定到可信内网，并在 NAS 反向代理上启用 HTTPS。

部署接口会立即返回任务 ID，Compose 会在后台执行；前端优先通过 `/api/jobs/{id}/events` 接收实时状态，断线时回退到 `/api/jobs/{id}` 查询。任务记录保存在 `jobs.json`，服务重启后未完成任务会明确标记为中断，不会伪装成仍在运行。
