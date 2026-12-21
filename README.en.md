# Dockdog

Dockdog is a lightweight Docker management console for NAS systems. It brings containers, Compose projects, images, volumes, networks, ports, and automation into one web interface, with an optional Agent that generates reviewable Compose drafts.

[简体中文](README.md)

## Screenshots

### Light theme

| Compose Projects | Agent Deployment |
| --- | --- |
| ![Compose projects page](docs/screenshots/compose-projects.png) | ![Agent deployment page](docs/screenshots/agent-deployment.png) |

### Dark theme

| Compose Projects | Agent Deployment |
| --- | --- |
| ![Compose projects page in dark theme](docs/screenshots/compose-projects-dark.png) | ![Agent deployment page in dark theme](docs/screenshots/agent-deployment-dark.png) |

## Features

- View container status, resource usage, images, volumes, and networks
- Create, edit, import, export, deploy, and roll back Compose projects
- Validate Compose files, port conflicts, health checks, and host bind mounts before deployment
- Track and reserve ports to help detect Compose conflicts
- Pull images asynchronously, inspect container logs, and open a container shell
- Schedule image updates, container restarts, Docker volume backups, and directory backups
- Generate Compose drafts through an optional OpenAI-compatible Agent
- Keep frequently used NAS service links in an application launcher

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
| `DOCKDOG_AI_API_KEY` | Server-side Agent API key; it is never shown in the UI |

Agent example:

```bash
DOCKDOG_PASSWORD='change-this-password' \
DOCKDOG_AI_MODEL=gpt-4o-mini \
DOCKDOG_AI_BASE_URL=https://api.openai.com/v1 \
DOCKDOG_AI_API_KEY='your-api-key' \
docker compose up --build
```

## Data and Backups

Dockdog stores Compose configuration, job state, updater settings, automation schedules, and backup records in `DOCKDOG_DATA_DIR/dockdog.db`. Containers, images, volumes, networks, and resource statistics are read from Docker in real time rather than stored as database snapshots.

The data directory also contains Compose working directories, Agent sessions, and backup archives. For a full migration or disaster recovery, stop the service and archive `/data`:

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

## Agent Deployment

Set the model name and OpenAI-compatible endpoint under “Settings → Agent Model”, or provide defaults with the environment variables above. The Agent collects required details through a conversation and produces Compose, `.env`, and `compose.override.yml` drafts. Every draft must be reviewed in the editor and pass the Compose preflight checks before deployment.

Password fields remain in the current browser page and are written to `.env` only when the draft enters the editor. Do not enter passwords in ordinary chat messages. Agent sessions use pigo and are stored under `DOCKDOG_DATA_DIR/agent-runtime`; the Docker image includes pigo v0.5.6.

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
