# Dockdog

[简体中文](README.md)

**Open your NAS apps and manage the containers behind them.**

Dockdog is a self-hosted dashboard for your NAS or home server. Keep your music library, photos, and everyday services in one launcher. When you need to deploy an app, check a log, or schedule an update, the controls are right there.

[Quick start](#quick-start) · [Screenshots](#screenshots)

## What You Can Do

- **Keep your favorite apps handy.** Search, group, and pin your services in a launcher you can make your own.
- **Deploy from a template.** Choose an app and adjust its ports and data folders. Dockdog flags port conflicts and mounts that need your confirmation before deploying.
- **See how your services are running.** Check container status, resource usage, and logs from the browser.
- **Schedule routine work.** Set up image updates, container restarts, and backups.
- **Ask the Agent in plain language.** Open the Agent from the bottom of any management page to check logs, prepare a deployment, or set up an update. High-risk changes require your approval.

## Screenshots

![Dockdog container overview](docs/screenshots/container-overview.png)

| Agent conversation | Image management |
| --- | --- |
| ![Agent inspecting containers](docs/screenshots/agent-conversation.png) | ![Image management](docs/screenshots/image-management.png) |

| Automation | Settings |
| --- | --- |
| ![Scheduled tasks](docs/screenshots/automation.png) | ![Dockdog settings](docs/screenshots/settings.png) |

## Quick Start

Docker Engine and Docker Compose are required. Access to the Docker socket is equivalent to host administration, so run Dockdog only on a trusted network and enable HTTPS on your NAS reverse proxy.

Save the following as `compose.yaml`. No source checkout or local build is required:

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

Start the service:

```bash
DOCKDOG_PASSWORD='change-this-password' docker compose up -d --pull always
```

Open <http://localhost:8080>. `DOCKDOG_PASSWORD` must be a long random password. Inject it through your NAS secret store or environment, and never commit it to the repository.

### Published images

Images are available as `xhongc/dockdog` on Docker Hub and `ghcr.io/xhongc/dockdog` on GHCR, both for `linux/amd64` and `linux/arm64`.

```bash
DOCKDOG_PASSWORD='change-this-password' docker compose up -d --pull always --no-build
```

The configuration above defaults to Docker Hub’s `edge` tag. Once a stable version is published, pin it with a version tag such as `DOCKDOG_IMAGE=xhongc/dockdog:0.2.0`. The `latest` tag is only created for stable releases. To use GHCR, set `DOCKDOG_IMAGE=ghcr.io/xhongc/dockdog:edge`.

- Push to `release`: publishes `edge` and `sha-<short commit>`.
- Push a semantic version tag such as `v0.2.0`: publishes `0.2.0`, `0.2`, and `latest`.
- Prerelease tags such as `v0.3.0-rc.1` publish the prerelease without updating `latest`.
- To retry, run **Publish image** manually on `release` or a version tag in Actions.

GHCR publishing uses the built-in `GITHUB_TOKEN`; no additional secret is required. The repository must allow Actions to write Packages. After the first publication, set the GitHub package visibility to Public for anonymous pulls. Forks publish to their own `ghcr.io/<owner>/<repo>`; adjust `DOCKDOG_IMAGE` accordingly.

### Also publish to Docker Hub

Under **Settings → Secrets and variables → Actions**, add:

| Type | Name | Value |
| --- | --- | --- |
| Secret | `DOCKERHUB_USERNAME` | Docker Hub username |
| Secret | `DOCKERHUB_PASSWORD` | Docker Hub access token with write access to the target repository |
| Variable (optional) | `DOCKERHUB_IMAGE` | Full image name, e.g. `yourname/dockdog`; defaults to `<DOCKERHUB_USERNAME>/dockdog` |

Then manually run **Publish image** in Actions. Both registries receive the same tags and architectures; the workflow also verifies both Docker Hub architectures can be pulled. Without either secret, only GHCR is published. Configuring only one secret fails with a configuration error.

Make the Docker Hub repository Public for anonymous pulls. Set `DOCKDOG_IMAGE=yourname/dockdog:edge` to use it. Store the token as a Secret, never as a plain Variable.

### Optional environment variables

| Variable | Description |
| --- | --- |
| `DOCKDOG_DATA_DIR` | Data directory; defaults to `.dockdog`. Compose uses `/data` inside the container. |
| `DOCKDOG_STORAGE_PATH` | Path used for the storage indicator in the sidebar |
| `DOCKDOG_BACKUP_KEY` | Enables chunked AES-GCM encryption for new volume and directory backups |
| `DOCKDOG_AI_MODEL` | Default Agent model on first startup |
| `DOCKDOG_AI_BASE_URL` | OpenAI-compatible API endpoint |
| `DOCKDOG_AI_API_KEY` | Fallback Agent API key; you can also save a key on the Settings → Agent model page. A key saved in the UI takes precedence over this variable and is never echoed back to the page |
| `DOCKDOG_AGENT_TOKEN` | Bearer token for external Agents calling `/api/agent/*`; it can start runs and invoke tools but cannot approve. When empty, only a signed-in browser session can use these endpoints |
| `DOCKDOG_AGENT_APPROVAL_TOKEN` | Optional separate approval token: it can only view runs and submit approvals, never start runs or invoke tools. Use a different random value from `DOCKDOG_AGENT_TOKEN` |
| `DOCKDOG_AGENT_YOLO` | Default YOLO mode before any Agent settings are saved: `1`/`true`/`yes`/`on` runs high-risk tools automatically after a preview without per-action approval (except calls that need new user-provided secrets). Once settings are saved from the UI, the saved value wins |
| `DOCKDOG_AGENT_DEPLOY_WAIT_SECONDS` | How long `deploy_project` waits for a deployment to finish; defaults to `180` and is clamped to 10–600 |

Agent example:

```bash
DOCKDOG_PASSWORD='change-this-password' \
DOCKDOG_AI_MODEL=gpt-4o-mini \
DOCKDOG_AI_BASE_URL=https://api.openai.com/v1 \
DOCKDOG_AI_API_KEY='your-api-key' \
DOCKDOG_AGENT_TOKEN='agent-long-random-token' \
DOCKDOG_AGENT_APPROVAL_TOKEN='approval-long-random-token' \
docker compose up --build
```

## Data and Backups

Dockdog stores Compose configuration, job state, updater settings, automation schedules, and backup records in `DOCKDOG_DATA_DIR/dockdog.db`. Containers, images, volumes, networks, and resource statistics are read from Docker in real time rather than stored as database snapshots.

The data directory also contains Compose working directories, legacy pigo Agent sessions, and backup archives. Agent-native run history is stored in the `agent_runs` table of `dockdog.db` (redacted arguments and messages only); raw arguments for pending approvals live only in process memory and are never written to disk. For a full migration or disaster recovery, stop the service and archive `/data`:

```bash
docker compose stop dockdog
mkdir -p /volume1/backup/dockdog
docker compose run --rm --no-deps -v /volume1/backup/dockdog:/backup --entrypoint sh dockdog -c 'tar -czf /backup/dockdog-data.tar.gz -C /data .'
docker compose start dockdog
```

To restore into a new or empty data volume, keep the service stopped and run:

```bash
docker compose stop dockdog
docker compose run --rm --no-deps -v /volume1/backup/dockdog:/backup --entrypoint sh dockdog -c 'tar -xzf /backup/dockdog-data.tar.gz -C /data'
docker compose start dockdog
```

Do not extract an archive into a volume containing newer data. Encrypted backups also require the original `DOCKDOG_BACKUP_KEY`; without it they cannot be restored.

The first volume backup pulls `busybox:1.36`. Directory backups do not follow symlinks, and host directories must be exposed to Dockdog through a read-only bind mount. Deleting a Docker volume permanently deletes its data.

## Agent-Native Architecture

Dockdog is now first an Agent-native control plane for NAS Docker operations that can be driven by a model or an external Agent; the web UI is one client of it. The original “chat generates a Compose draft” flow remains available through compatibility endpoints, but the new workbench and runtime do not depend on pigo.

### Layers

| Layer | Code | Responsibility |
| --- | --- | --- |
| Capabilities (tools) | `agent_tools.go`, `internal/agent/registry.go` | Registers container, project, resource, port, automation, and deployment capabilities as tools with JSON Schema; each tool declares `risk` and `scope` |
| Orchestration | `internal/agent/runtime.go`, `internal/agent/model.go` | Calls the OpenAI-compatible `/chat/completions` function-calling API and loops over “model decision → tool call → result feedback” for at most 8 model turns per run |
| Governance | `internal/agent/runtime.go`, `internal/agent/types.go` | Session exclusivity, approval pause for high-risk tools, argument redaction, run/step state machines, and audit events |
| Persistence | `internal/agent/store.go`, `store.go` | The `agent_runs` table stores runs, steps, redacted messages, and approval summaries; raw arguments for pending approvals stay in process memory only |
| Interface | `agent_api.go` | The `/api/agent/*` HTTP API and the Agent workbench UI |
| Shared business entry | `compose_deploy.go` | The HTTP `/api/compose` endpoint and the `deploy_project` tool share `beginComposeDeployment`, so preflight, port-conflict, and rollback logic cannot drift apart |

### Lifecycle of a run

1. A client (the Agent workbench or an external Agent) calls `POST /api/agent/runs`. Dockdog immediately returns `202` with a `queued` run and executes it in the background.
2. The runtime sends the session history, the system prompt, and the tool definitions within the caller's `scope` to the model.
3. When the model returns `tool_calls`, the runtime validates arguments and permissions for each call:
   - Low-risk (read-only) tools run immediately and their results are fed back to the model as `tool` messages.
   - High-risk tools run `Inspect` first to build an impact preview without performing the real operation. The run then pauses as `awaiting_approval` and keeps the session locked.
   - Unknown tools, invalid arguments, missing scopes, or a failed preview become error steps fed back to the model; they do not abort the run.
4. While awaiting approval, the client submits a decision for every pending call via `POST /api/agent/runs/{id}/approve`. If an approved call's arguments contain `DOCKDOG_SECRET_*` placeholders, the request must also supply a value for each placeholder in the `secrets` field. Approved calls execute (with secrets substituted into the raw arguments in memory only); rejected calls are recorded as `rejected` and the rejection is reported back to the model before the loop continues.
5. When the model stops calling tools, the run finishes as `completed` with a final reply. Model errors, exceeding the turn limit, or persistence failures finish it as `failed`.

Run statuses: `queued`, `running`, `awaiting_approval`, `completed`, `failed`. Step statuses: `pending`, `completed`, `rejected`, `error`.

### Approval and security semantics

- High-risk tools (`risk=high`) are not executed directly by the model by default. Direct HTTP calls must either carry `"approved": true` or go through the human approval flow during a run.
- YOLO mode is off by default. Enable it in Settings → Agent model, or set `DOCKDOG_AGENT_YOLO` (`1`/`true`/`yes`/`on`) before the first startup while no settings have been saved; saved UI settings take precedence afterward. When enabled, high-risk tools in the new runtime still run `Inspect` for a preview and record the step, then execute automatically without entering `awaiting_approval`. The run only pauses when a call contains `DOCKDOG_SECRET_*` placeholders that cannot be reused from the project and need new values from the user. Secrets are still substituted in memory only, every invocation remains audited, `/api/agent/manifest` reports `runtime.yolo`, and direct tool invocations no longer require `approved: true`. The legacy `/api/ai/*` agent also skips per-action approval, except `deploy_draft` drafts containing `DOCKDOG_SECRET_*` markers still require approval to collect passwords.
- Separation of duties: `DOCKDOG_AGENT_TOKEN` can start runs and invoke tools but can never approve — `POST /api/agent/runs/{id}/approve` returns `403` with `"approvalRequired": true`. Only a signed-in browser session or the separately configured `DOCKDOG_AGENT_APPROVAL_TOKEN` may approve, and the approval token can only call `GET /api/agent/manifest`, `GET /api/agent/runs`, `GET /api/agent/runs/{id}`, and `POST /api/agent/runs/{id}/approve`. If both variables hold the same value, the caller only gets the agent token's rights and still cannot approve.
- Dangerous Compose settings are blocked server-side: `preflight_compose` and `deploy_project` inspect the normalized config (after overrides, anchors, and short syntax are expanded) for `privileged`, `host` in `network_mode` / `pid` / `ipc` / `uts` / `userns_mode` / `cgroup`, dangerous `cap_add` values (`ALL`, `SYS_ADMIN`, `SYS_MODULE`, `SYS_PTRACE`, `SYS_RAWIO`, `DAC_READ_SEARCH`), `security_opt` containing `unconfined` or `label:disable`, host `devices`, and mounts of `docker.sock` / `podman.sock` / `containerd.sock`. When any are found, `preflight_compose` reports them in `safetyIssues` and `deploy_project` fails immediately so the model can fix the config (`beginComposeDeployment` returns `422` with `safetyIssues`); the call never reaches approval or deployment. Manual deployments in the Compose editor are not restricted: `/api/compose` does not enforce this, and `/api/compose/preflight` merely returns `safetyIssues`, which the editor shows as a confirmation notice.
- Tool arguments are redacted before they are written to runs, steps, and messages: values of keys such as `password`, `apiKey`, and `token`, plus password-like variables in `.env` and Compose files, are replaced with `[已隐藏]`. The only exception is the `DOCKDOG_SECRET_<UPPER_NAME>` placeholder, which is preserved so the approval card knows which secrets to collect.
- Raw arguments for pending calls exist only in `Runtime` memory; `agent_runs`, steps, and messages only ever contain redacted arguments. Secret values typed by the user at approval time are likewise used in process memory for that execution only: they are never written to the database, never added to messages or steps, never sent to the model, and are discarded once the call finishes.
- Reusing secrets when updating a project: only when `deploy_project` has `replace` set to `true`, a line in the new `.env` reads `KEY=DOCKDOG_SECRET_<KEY>` (the placeholder name matches the upper-cased variable name, e.g. `DB_PASSWORD=DOCKDOG_SECRET_DB_PASSWORD`), and the same variable has a real value in the project's saved `.env`, does the server reuse the old value. Reused values are never listed, persisted, or sent to the model; they are substituted in process memory after approval. The pending call lists only the placeholder names in `reusedSecrets` (no values), and the approval card shows “将沿用项目当前保存的密钥”. To rotate or add a secret, the model uses a different placeholder name (e.g. `DB_PASSWORD=DOCKDOG_SECRET_DB_PASSWORD_NEW`) and the user still fills it in on the approval card.
- Removing a project: `remove_project` runs `docker compose down --remove-orphans`, then deletes the project configuration saved in Dockdog along with the `compose.yml`, `compose.override.yml`, and `.env` files Dockdog wrote. Host bind-mount directories and data under relative bind mounts are never deleted, and the project directory is kept if it still contains other files. `removeVolumes` defaults to `false`, keeping Compose-declared named volumes and anonymous volumes; when `true`, `-v` is appended to remove them, and their data cannot be recovered.
- Pending approvals become invalid after a process restart (`Approve` returns `409` with `"expired": true`). On startup, `FailInterrupted` marks unfinished runs as `failed` so nothing stays “running” forever.
- The model can only use tools within the caller's scopes: `read` (queries and preflight), `operate` (container and project actions), and `deploy` (project deployment). A browser login session has all scopes, and the tool list offered to the model is filtered by scope as well.
- Every tool invocation is recorded in the existing audit log through the `OnInvoke` hook (`agent.tool.completed` / `agent.tool.error`).
- The Agent never reads or echoes `DOCKDOG_AI_API_KEY`, `DOCKDOG_PASSWORD`, or `DOCKDOG_AGENT_TOKEN`. Deployment tools tell the model to write `DOCKDOG_SECRET_<UPPER_NAME>` placeholders wherever a password or key is required; the approval card renders a password field for each placeholder, so the user never has to leave the conversation for the editor.

### Tools

| Tool | Description | Risk | Scope |
| --- | --- | --- | --- |
| `system_status` | Docker and host status overview | Low | read |
| `list_containers` | List containers with state, image, and ports | Low | read |
| `get_container_details` | Inspect a single container | Low | read |
| `get_container_logs` | Read container logs (truncated) | Low | read |
| `list_projects` | List managed Compose projects | Low | read |
| `get_project` | Show a project's configuration and state; sensitive values come back as `[已隐藏]`, so read it first and keep unchanged parts when modifying a project | Low | read |
| `list_resources` | List images, volumes, and networks | Low | read |
| `list_ports` | Show port usage and reservations | Low | read |
| `list_automation` | List automation jobs and backup schedules | Low | read |
| `get_job` | Check background job progress; finished deployment jobs include access URLs | Low | read |
| `preflight_compose` | Validate Compose, `.env`, override, ports, and mounts, and report risky settings the Agent may not deploy in `safetyIssues`; does not change the system | Low | read |
| `deploy_project` | Start a Compose deployment job and wait for it (180 s by default), returning the status and `accessUrls`; refuses dangerous settings (the error includes `safetyIssues`); can replace an existing project, reusing unchanged secrets by placeholder | High (approval required) | deploy |
| `manage_project` | Start, stop, restart, update, or roll back a project | High (approval required) | operate |
| `remove_project` | Stop and remove all containers of a project and delete its saved configuration in Dockdog; `removeVolumes: true` also removes declared named and anonymous volumes | High (approval required) | operate |
| `manage_container` | Start, stop, restart, pause, unpause, kill, or remove a container | High (approval required) | operate |

The authoritative argument JSON Schema always comes from the running instance: `GET /api/agent/manifest` or `GET /api/agent/tools`.

### Agent workbench

Open the Agent from the input bar at the bottom of the page. The conversation shows progress, change previews, and approval cards. The panel menu provides conversation history and the tool catalog. Enter any required secrets in the approval card, or reuse saved secrets when updating a project. To get started, configure a model under Settings → Agent Model.

The model name and endpoint come from the settings page or the `DOCKDOG_AI_MODEL` and `DOCKDOG_AI_BASE_URL` environment variables. The API key can be entered on the settings page (stored server-side, never echoed back, and clearable at any time) and falls back to the server-side `DOCKDOG_AI_API_KEY` environment variable when not saved. The former “Agent Deployment” form chat is no longer the default entry point.

### Compatibility

- Legacy pigo chat endpoints (`/api/ai/chat`, `/api/ai/sessions`, ...) and pigo sessions under `DOCKDOG_DATA_DIR/agent-runtime` keep working for old clients. The image still bundles pigo v0.5.6, but the new runtime, workbench, and external Agent API do not depend on it.
- Existing `/api/compose`, container, and project endpoints are unchanged. All new Agent APIs live under the `/api/agent/` prefix.

## Agent API

All `/api/agent/*` endpoints return JSON with `Cache-Control: no-store`. Authenticate with one of:

- The session cookie from a browser login (all scopes, may approve).
- `Authorization: Bearer <DOCKDOG_AGENT_TOKEN>`: valid for `/api/agent/*` only, with the read / operate / deploy scopes; it cannot access other management endpoints and cannot approve (`/approve` returns `403` with `"approvalRequired": true`).
- `Authorization: Bearer <DOCKDOG_AGENT_APPROVAL_TOKEN>` (optional): may only read the manifest, the run list, and single runs, and submit approvals; it cannot start runs, invoke tools, or call anything else (`403`).

Missing or invalid credentials return `401` with `WWW-Authenticate: Bearer realm="dockdog-agent"`. When `DOCKDOG_AGENT_TOKEN` is empty, only a browser session can access the API; when `DOCKDOG_AGENT_APPROVAL_TOKEN` is not set, only a browser session can approve. Use distinct long random values for the two tokens and store them like an admin password; if both are set to the same value, the server only grants agent token rights and approval still fails.

| Method | Path | Description |
| --- | --- | --- |
| GET | `/api/agent/manifest` | Protocol version, auth status (including `agentTokenCanApprove: false` and whether `approvalToken` is configured), model configuration status, endpoint list, and tool JSON Schema |
| GET | `/api/agent/tools` | Tool list within the caller's scopes |
| POST | `/api/agent/tools/{name}/invoke` | Invoke a tool directly, without a model |
| POST | `/api/agent/runs` | Start an Agent run and immediately return `202` |
| GET | `/api/agent/runs?sessionId=&limit=` | List recent runs; with `sessionId`, returns that session in ascending time order |
| GET | `/api/agent/runs/{id}` | Fetch one run's status, steps, pending calls, and final reply |
| POST | `/api/agent/runs/{id}/approve` | Submit decisions (and any required secrets) for pending calls and resume the run |

### 1. Read the manifest

```bash
curl -s http://localhost:8080/api/agent/manifest \
  -H "Authorization: Bearer $DOCKDOG_AGENT_TOKEN" \
  | jq '{agentProtocol, auth, runtime, tools: [.tools[].name]}'
```

### 2. Invoke a low-risk tool directly

```bash
curl -s http://localhost:8080/api/agent/tools/system_status/invoke \
  -H "Authorization: Bearer $DOCKDOG_AGENT_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"arguments":{}}'
# {"ok":true,"tool":"system_status","result":{...}}
```

### 3. High-risk tools: preview first, then approve

Calling a high-risk tool without `approved` performs no action and returns `409` with an impact preview:

```bash
curl -s -i http://localhost:8080/api/agent/tools/manage_project/invoke \
  -H "Authorization: Bearer $DOCKDOG_AGENT_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"arguments":{"name":"music_tag_web","action":"restart"}}'
# HTTP/1.1 409 Conflict
# {"requiresApproval":true,"tool":{...},"preview":{"name":"music_tag_web","action":"restart","impact":"..."}}
```

Once the preview looks right, approve explicitly:

```bash
curl -s http://localhost:8080/api/agent/tools/manage_project/invoke \
  -H "Authorization: Bearer $DOCKDOG_AGENT_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"arguments":{"name":"music_tag_web","action":"restart"},"approved":true}'
# {"ok":true,"tool":"manage_project","result":{"ok":true,"name":"music_tag_web","action":"restart"}}
```

Error statuses: `400` for invalid arguments; `404` for an unknown tool; `422` when the preview fails (for example a port conflict or a missing project), with `requiresApproval: false`; `502` when execution fails.

### 4. Start a conversational run

```bash
curl -s http://localhost:8080/api/agent/runs \
  -H "Authorization: Bearer $DOCKDOG_AGENT_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"message":"Check which containers are not running and explain why"}'
# HTTP/1.1 202 Accepted
# {"run":{"id":"...","sessionId":"...","status":"queued","prompt":"...","steps":[]}}
```

`message` is limited to 8000 characters. A `sessionId` can have only one active run at a time; another submission returns `409`. Pass the returned `sessionId` on the next submission to continue the conversation. If no model is configured, the endpoint returns `503`.

### 5. Poll the run

```bash
curl -s http://localhost:8080/api/agent/runs/<runId> \
  -H "Authorization: Bearer $DOCKDOG_AGENT_TOKEN" \
  | jq '.run | {status, steps: [.steps[] | {name, status}], pending, reply, error}'
```

- `queued` / `running`: keep polling.
- `completed`: read `reply` and the per-step results. Deployment steps include `status` and `accessUrls` derived from fixed TCP published ports in the Compose config; if the wait timed out while the job was still running, the result has `pending: true` and a `jobId` to check later with `get_job` or the Compose project page.
- `failed`: read `error`.
- `awaiting_approval`: each entry in `pending` has an `id`, `name`, `title`, `risk`, redacted `arguments`, a `preview`, and a `secrets` list of placeholder names that need values (omitted when empty); decide each one.

### 6. Approve and continue

```bash
curl -s http://localhost:8080/api/agent/runs/<runId>/approve \
  -H "Authorization: Bearer $DOCKDOG_AGENT_APPROVAL_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"decisions":{"<callId>":true},"secrets":{"<callId>":{"DOCKDOG_SECRET_DB_PASSWORD":"<secret-value>"}}}'
# HTTP/1.1 202 Accepted
# {"run":{"id":"...","status":"queued",...}}
```

`decisions` must cover every pending call (`true` to approve, `false` to reject), otherwise the endpoint returns `400`. If an approved call's raw arguments (kept in server process memory) contain `DOCKDOG_SECRET_*` placeholders, `secrets` must provide a non-empty value for each of them, or the endpoint also returns `400`. Secret names must match `DOCKDOG_SECRET_[A-Z0-9_]+`, each value is limited to 8192 bytes, and the request body is limited to 64 KB. Rejected calls need no secrets. Secret values are substituted into the raw arguments in memory right before execution; they are never persisted or sent to the model. After approval the run returns to `queued`; keep polling `GET /api/agent/runs/<runId>` for the result. A run that is not awaiting approval returns `409`; if a process restart invalidated the approval, the response is `409` with `"expired": true` and the task must be started again. Approvals are only accepted from a browser session cookie or `DOCKDOG_AGENT_APPROVAL_TOKEN`; calling this endpoint with `DOCKDOG_AGENT_TOKEN` returns `403` with `"approvalRequired": true`.

### 7. Review session history

```bash
curl -s "http://localhost:8080/api/agent/runs?sessionId=<sessionId>&limit=20" \
  -H "Authorization: Bearer $DOCKDOG_AGENT_TOKEN" \
  | jq '.runs[] | {id, status, prompt, reply, updatedAt}'
```

The list endpoint returns run summaries only (no internal model messages). `limit` defaults to 30 and is capped at 100.

## Local Development

```bash
npm install
npm run build
DOCKDOG_PASSWORD='change-this-password' go run .
```

React sources live in `frontend/`; the build output is written to `web/` and embedded by Go. Run the checks with:

```bash
go test ./...
go vet ./...
node --test frontend/src/agentDraft.test.js
```

## NAS Recommendations

- Put NAS paths such as `/volume1/docker` or `/share/Container` in Compose bind mounts.
- Before backing up a host directory, expose it as a read-only mount such as `/volume1/media:/backup-sources/media:ro`.
- Dockdog removes containers but does not remove bind-mounted directories; back up application data separately.
- Dockdog currently uses a single-admin model, with sessions expiring after 24 hours by default.

## Contributing and License

Issues and pull requests are welcome. Run the Go, frontend, and Compose checks from CI before submitting a change.

Dockdog's design study was informed by [Arcane](https://github.com/getarcaneapp/arcane). Attribution and licensing details are documented in [ATTRIBUTION.md](ATTRIBUTION.md).
