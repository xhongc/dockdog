#!/usr/bin/env node
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import YAML from 'yaml';

const statePath = process.env.DOCKDOG_FAKE_DOCKER_STATE;
if (!statePath) {
  console.error('DOCKDOG_FAKE_DOCKER_STATE is not set');
  process.exit(1);
}
const load = () => JSON.parse(fs.readFileSync(statePath, 'utf8'));
const save = state => {
  state.calls = state.calls || [];
  state.calls.push({ args: process.argv.slice(2), at: Date.now() });
  if (state.calls.length > 500) state.calls = state.calls.slice(-500);
  fs.writeFileSync(statePath, JSON.stringify(state, null, 2));
};
const fail = message => { console.error(message); process.exit(1); };
const out = value => process.stdout.write(typeof value === 'string' ? value : JSON.stringify(value));

const args = process.argv.slice(2);
const command = args[0];

function findImage(state, reference) {
  return state.images.find(image =>
    image.id === reference ||
    `${image.repository}:${image.tag}` === reference ||
    (image.repoDigests || []).some(digest => digest === reference || digest.endsWith('@' + reference))
  );
}
function findContainer(state, reference) {
  return state.containers.find(item => item.id === reference || item.name === reference || item.id.startsWith(reference));
}
function containerJson(item) {
  return {
    ID: item.id,
    Names: item.name,
    Image: item.image,
    State: item.state,
    Status: item.status,
    Ports: item.ports || '',
    Project: item.project || '',
    Health: item.health || '',
  };
}
function containerRecord(state, service, project, svc, projectDir) {
  const ports = (svc.ports || []).filter(port => port.published != null).map(port => `0.0.0.0:${port.published}->${port.target}/${port.protocol || 'tcp'}`).join(', ');
  const mounts = (svc.volumes || []).filter(volume => volume.source).map(volume => ({
    Type: volume.type || 'volume', Source: volume.source, Destination: volume.target, RW: !String(volume.read_only || '').includes('true'),
  }));
  const environment = Object.entries(svc.environment || {}).map(([key, value]) => `${key}=${value ?? ''}`);
  const name = `${project}-${service}-1`;
  const existing = state.containers.find(item => item.project === project && item.service === service);
  return {
    id: existing?.id || `${project}-${service}-c1`,
    name, service, image: svc.image || 'scratch', state: 'running', status: 'Up 1 second',
    ports, project, health: svc.healthcheck ? 'healthy' : '', logs: `${service}: started\n`, env: environment,
    mounts, labels: { 'com.docker.compose.project': project, 'com.docker.compose.service': service },
    networks: { bridge: { IPAddress: '172.17.0.2' } }, restartPolicy: svc.restart || 'no', restartCount: 0,
    created: new Date().toISOString(),
  };
}

function parseEnvFile(file) {
  const env = {};
  if (!file || !fs.existsSync(file)) return env;
  for (const line of fs.readFileSync(file, 'utf8').split(/\r?\n/)) {
    const trimmed = line.trim();
    if (!trimmed || trimmed.startsWith('#')) continue;
    const index = trimmed.indexOf('=');
    if (index < 0) continue;
    let value = trimmed.slice(index + 1).trim();
    if ((value.startsWith('"') && value.endsWith('"')) || (value.startsWith("'") && value.endsWith("'"))) value = value.slice(1, -1);
    env[trimmed.slice(0, index).trim()] = value;
  }
  return env;
}

function interpolateValue(value, env) {
  if (typeof value === 'string') {
    return value.replace(/\$\{([A-Za-z_][A-Za-z0-9_]*)(?:(:-|-|:\?|\?)([^}]*))?\}|\$([A-Za-z_][A-Za-z0-9_]*)/g, (_, name, op, fallback, plain) => {
      name = name || plain; op = op || ''; fallback = fallback ?? '';
      const current = env[name];
      if (op === ':-' || op === '-') return current !== undefined && (op === '-' || current !== '') ? current : fallback;
      if (op === ':?' || op === '?') {
        if (current === undefined || (op === ':?' && current === '')) throw new Error(`required variable ${name} is missing: ${fallback}`);
        return current;
      }
      return current ?? '';
    });
  }
  if (Array.isArray(value)) return value.map(entry => interpolateValue(entry, env));
  if (value && typeof value === 'object') {
    const result = {};
    for (const [key, entry] of Object.entries(value)) result[key] = interpolateValue(entry, env);
    return result;
  }
  return value;
}

function normalizePort(port) {
  if (typeof port === 'number') return { target: port, protocol: 'tcp', published: null };
  if (port && typeof port === 'object') {
    const published = port.published === undefined || port.published === null || port.published === '' ? null : String(port.published);
    return { ...port, target: Number(port.target), protocol: port.protocol || 'tcp', published };
  }
  const text = String(port);
  let protocol = 'tcp';
  let body = text;
  const slash = body.lastIndexOf('/');
  if (slash >= 0) { protocol = body.slice(slash + 1) || 'tcp'; body = body.slice(0, slash); }
  const parts = body.split(':');
  const target = Number(parts[parts.length - 1].split('-')[0]);
  if (parts.length === 1) return { target, protocol, published: null };
  return { target, protocol, published: parts[parts.length - 2], host_ip: parts.length > 2 ? parts.slice(0, -2).join(':') : undefined };
}

function normalizeVolume(volume, projectDir) {
  if (volume && typeof volume === 'object') {
    let type = volume.type;
    let source = volume.source;
    if (!type) type = source && (source.startsWith('/') || source.startsWith('.')) ? 'bind' : 'volume';
    if (type === 'bind' && source) source = path.isAbsolute(source) ? source : path.resolve(projectDir, source);
    return { ...volume, type, source, target: volume.target };
  }
  const parts = String(volume).split(':');
  if (parts.length === 1) return { type: 'volume', target: parts[0] };
  const source = parts[0];
  const target = parts[1];
  const mode = parts[2] || '';
  const isBind = source.startsWith('/') || source.startsWith('.') || source.startsWith('~');
  return {
    type: isBind ? 'bind' : 'volume',
    source: isBind ? path.resolve(projectDir, source) : source,
    target, read_only: mode.split(',').includes('ro'), ...(mode ? { mode } : {}),
  };
}

function normalizeDepends(depends) {
  if (!depends) return undefined;
  if (Array.isArray(depends)) return Object.fromEntries(depends.map(name => [name, { condition: 'service_started', required: true }]));
  return Object.fromEntries(Object.entries(depends).map(([name, value]) => [name, typeof value === 'object' ? { condition: 'service_started', ...value } : { condition: String(value) }]));
}

function normalizeEnvironment(environment) {
  if (!environment) return {};
  if (Array.isArray(environment)) {
    const result = {};
    for (const entry of environment) {
      const index = String(entry).indexOf('=');
      if (index < 0) result[String(entry)] = process.env[String(entry)] ?? '';
      else result[String(entry).slice(0, index)] = String(entry).slice(index + 1);
    }
    return result;
  }
  return { ...environment };
}

function mergeService(base, over) {
  const result = { ...base, ...over };
  for (const key of ['ports', 'volumes', 'devices', 'cap_add', 'security_opt', 'profiles']) {
    if (Array.isArray(base[key]) && Array.isArray(over[key])) result[key] = [...base[key], ...over[key]];
  }
  if (base.environment || over.environment) result.environment = { ...normalizeEnvironment(base.environment), ...normalizeEnvironment(over.environment) };
  if (base.depends_on || over.depends_on) result.depends_on = { ...(base.depends_on || {}), ...(over.depends_on || {}) };
  return result;
}

function loadCompose(compose) {
  const projectDir = compose.projectDir || (compose.files.length ? path.dirname(compose.files[0]) : process.cwd());
  const env = { ...process.env };
  const envFiles = compose.envFiles.length ? compose.envFiles : [path.join(projectDir, '.env')];
  for (const file of envFiles) Object.assign(env, parseEnvFile(file));
  const raw = { services: {} };
  for (const file of compose.files) {
    if (!fs.existsSync(file)) throw new Error(`open ${file}: no such file or directory`);
    const text = fs.readFileSync(file, 'utf8');
    if (!text.trim()) continue;
    let parsed;
    try { parsed = YAML.parse(text) || {}; } catch (error) { throw new Error(`yaml: ${error.message}`); }
    parsed = interpolateValue(parsed, env);
    if (!parsed.services || typeof parsed.services !== 'object') continue;
    for (const [serviceName, service] of Object.entries(parsed.services)) {
      raw.services[serviceName] = raw.services[serviceName] ? mergeService(raw.services[serviceName], service || {}) : (service || {});
    }
  }
  const normalized = { name: compose.project || 'compose', services: {} };
  for (const [serviceName, service] of Object.entries(raw.services)) {
    const normalizedService = {
      ...service,
      name: service.name || serviceName,
      ports: (service.ports || []).map(normalizePort),
      volumes: (service.volumes || []).map(volume => normalizeVolume(volume, projectDir)),
      environment: normalizeEnvironment(service.environment),
      depends_on: normalizeDepends(service.depends_on),
      privileged: Boolean(service.privileged),
      network_mode: service.network_mode || '',
      pid: service.pid || '',
      ipc: service.ipc || '',
      uts: service.uts || '',
      userns_mode: service.userns_mode || '',
      cgroup: service.cgroup || '',
      cap_add: service.cap_add || [],
      security_opt: service.security_opt || [],
      devices: service.devices || [],
      profiles: service.profiles || [],
    };
    if (!normalizedService.depends_on) delete normalizedService.depends_on;
    normalized.services[serviceName] = normalizedService;
  }
  return { normalized, projectDir };
}

function parseComposeArgs(rest) {
  const compose = { project: '', projectDir: '', files: [], envFiles: [], command: '', commandArgs: [] };
  let index = 0;
  while (index < rest.length) {
    const arg = rest[index];
    if (arg === '-p' || arg === '--project-name') { compose.project = rest[++index]; index++; continue; }
    if (arg === '--project-directory') { compose.projectDir = rest[++index]; index++; continue; }
    if (arg === '-f' || arg === '--file') { compose.files.push(rest[++index]); index++; continue; }
    if (arg === '--env-file') { compose.envFiles.push(rest[++index]); index++; continue; }
    if (arg.startsWith('-')) { index++; continue; }
    compose.command = arg;
    compose.commandArgs = rest.slice(index + 1);
    break;
  }
  if (!compose.project) compose.project = path.basename(compose.projectDir || process.cwd());
  return compose;
}

function updateImageFromManifest(state, imageRef) {
  const image = findImage(state, imageRef);
  if (!image) return;
  const manifest = state.manifests?.[imageRef] || state.manifests?.[`${image.repository}:${image.tag}`];
  if (!manifest) return;
  image.id = manifest.configDigest;
  image.digest = manifest.digest;
  image.repoDigests = [`${image.repository}@${manifest.digest}`];
}

function composeCommand(rest) {
  const state = load();
  const compose = parseComposeArgs(rest);
  const cmd = compose.command;
  if (!cmd) fail('docker compose: missing command');
  if (cmd === 'config') {
    const { normalized } = loadCompose(compose);
    if (compose.commandArgs.includes('--quiet') || compose.commandArgs.includes('-q')) { out(JSON.stringify(normalized)); return; }
    out(JSON.stringify(normalized, null, 2));
    save(state);
    return;
  }
  if (cmd === 'pull') {
    const { normalized } = loadCompose(compose);
    for (const service of Object.values(normalized.services)) {
      if (!service.image) continue;
      updateImageFromManifest(state, service.image);
      process.stdout.write(`Pulled ${service.image}\n`);
    }
    save(state);
    return;
  }
  if (cmd === 'up') {
    const { normalized } = loadCompose(compose);
    if (state.failCompose?.[compose.project]) {
      const message = state.failCompose[compose.project];
      delete state.failCompose[compose.project];
      save(state);
      fail(`compose up failed for ${compose.project}: ${message}`);
    }
    if (!Object.keys(normalized.services).length) fail('no service selected');
    state.compose = state.compose || {};
    state.compose[compose.project] = { services: normalized.services, at: Date.now() };
    for (const [serviceName, service] of Object.entries(normalized.services)) {
      const record = containerRecord(state, serviceName, compose.project, service, compose.projectDir);
      const index = state.containers.findIndex(item => item.project === compose.project && item.service === serviceName);
      if (index >= 0) state.containers[index] = record; else state.containers.push(record);
    }
    for (const service of Object.values(normalized.services)) {
      process.stdout.write(`Container ${compose.project}-${service.name}-1 Started\n`);
    }
    save(state);
    return;
  }
  if (cmd === 'down') {
    const removeVolumes = compose.commandArgs.includes('-v') || compose.commandArgs.includes('--volumes');
    const projectContainers = state.containers.filter(item => item.project === compose.project);
    if (removeVolumes) {
      const names = new Set();
      for (const container of projectContainers) for (const mount of container.mounts || []) if (mount.Type === 'volume' && mount.Source) names.add(mount.Source);
      const composeState = state.compose?.[compose.project];
      if (composeState) for (const service of Object.values(composeState.services || {})) for (const volume of service.volumes || []) if (volume.type === 'volume' && volume.source) names.add(volume.source);
      state.volumes = state.volumes.filter(volume => !names.has(volume.name));
    }
    state.containers = state.containers.filter(item => item.project !== compose.project);
    if (state.compose) delete state.compose[compose.project];
    process.stdout.write(`Container ${compose.project} Removed\n`);
    save(state);
    return;
  }
  if (cmd === 'ps') {
    const statuses = state.containers.filter(item => item.project === compose.project).map(item => ({
      Service: item.service || item.name.replace(new RegExp(`^${compose.project}-`), '').replace(/-1$/, ''),
      State: item.state === 'running' ? 'running' : item.state, Health: item.health || '', ExitCode: item.state === 'running' ? 0 : 0, Name: item.name,
    }));
    out(JSON.stringify(statuses));
    return;
  }
  if (['start', 'stop', 'restart', 'pause', 'unpause'].includes(cmd)) {
    const selected = state.containers.filter(item => item.project === compose.project && (compose.commandArgs.length === 0 || compose.commandArgs.some(arg => item.name === arg || item.service === arg)));
    for (const item of selected) {
      if (cmd === 'stop') { item.state = 'exited'; item.status = 'Exited (0) 1 second ago'; }
      else if (cmd === 'pause') { item.state = 'paused'; item.status = 'Up 1 minute (Paused)'; }
      else { item.state = 'running'; item.status = 'Up 1 second'; }
    }
    save(state);
    return;
  }
  fail(`docker compose ${cmd}: not supported by fake`);
}

if (command === 'version') {
  out('29.0.0-fake\n');
} else if (command === 'ps') {
  const state = load();
  const filters = [];
  for (let i = 1; i < args.length; i++) if (args[i] === '--filter' && args[i + 1]) filters.push(args[++i]);
  const labelProject = filters.find(value => value.startsWith('label=com.docker.compose.project='));
  if (labelProject) {
    const project = labelProject.slice('label=com.docker.compose.project='.length);
    out(state.containers.filter(item => item.project === project).map(item => item.id).join('\n') + '\n');
  } else if (filters.some(value => value.startsWith('volume='))) {
    const volume = filters.find(value => value.startsWith('volume=')).slice('volume='.length);
    const lines = state.containers.filter(item => (item.mounts || []).some(mount => mount.Source === volume)).map(item => [item.id, item.name, item.image, item.state, item.status, item.ports || ''].join('\t'));
    out(lines.join('\n') + (lines.length ? '\n' : ''));
  } else {
    out(state.containers.map(item => JSON.stringify(containerJson(item))).join('\n') + (state.containers.length ? '\n' : ''));
  }
} else if (command === 'stats') {
  const state = load();
  const ids = args.filter(arg => !arg.startsWith('-') && arg !== 'stats' && arg !== '--no-stream' && !arg.includes('{{') && !arg.includes('json'));
  const selected = ids.length ? state.containers.filter(item => ids.some(id => item.id === id || item.name === id)) : state.containers;
  out(selected.map(item => JSON.stringify({ Name: item.name, CPUPerc: item.cpu || '1.25%', MemUsage: item.memUsage || '32MiB / 1GiB', MemPerc: item.memPerc || '3.13%' })).join('\n') + (selected.length ? '\n' : ''));
} else if (command === 'container' && args[1] === 'inspect') {
  const state = load();
  const item = findContainer(state, args[2]);
  if (!item) fail(`Error response from daemon: No such container: ${args[2]}`);
  out(JSON.stringify([{
    Id: item.id, Name: '/' + item.name, Created: item.created || '2026-01-01T00:00:00Z', RestartCount: item.restartCount || 0,
    Config: { Image: item.image, Env: item.env || [], Labels: item.labels || {} },
    State: { Status: item.state }, HostConfig: { RestartPolicy: { Name: item.restartPolicy || 'no' } },
    Mounts: item.mounts || [], NetworkSettings: { Networks: item.networks || { bridge: {} } },
  }]));
  save(state);
} else if (command === 'image' && args[1] === 'inspect') {
  const state = load();
  const image = findImage(state, args[2]);
  if (!image) fail(`Error response from daemon: No such image: ${args[2]}`);
  out(JSON.stringify([{
    Id: image.id, RepoTags: image.repository === '<none>' ? [] : [`${image.repository}:${image.tag}`], RepoDigests: image.repoDigests || [],
    Size: image.sizeBytes || 145000000, Created: image.created || '2026-01-01T00:00:00Z', Os: image.os || 'linux', Architecture: image.architecture || 'amd64',
    Config: { Labels: image.labels || {} },
  }]));
  save(state);
} else if (command === 'image' && args[1] === 'rm') {
  const state = load();
  for (const id of args.slice(2)) {
    const image = findImage(state, id);
    if (!image) fail(`Error response from daemon: No such image: ${id}`);
    const used = state.containers.some(item => item.image === `${image.repository}:${image.tag}` || item.image === image.id);
    if (used && !state.forceImageDelete) fail(`Error response from daemon: conflict: unable to delete ${id} (must be forced) - image is being used by stopped container`);
    state.images = state.images.filter(item => item.id !== image.id || item.repository !== image.repository || item.tag !== image.tag);
    out(`Deleted: ${image.id}\n`);
  }
  save(state);
} else if (command === 'image' && args[1] === 'prune') {
  const state = load();
  const dangling = state.images.filter(image => image.repository === '<none>' || image.tag === '<none>');
  state.images = state.images.filter(image => !dangling.includes(image));
  out(`Deleted Images:\n${dangling.map(image => 'deleted: ' + image.id).join('\n')}\n\nTotal reclaimed space: 12.5MB\n`);
  save(state);
} else if (command === 'images') {
  const state = load();
  out(state.images.map(image => JSON.stringify({ ID: image.id, Repository: image.repository, Tag: image.tag, Size: image.size || '142MB', CreatedAt: image.createdAt || '2 weeks ago' })).join('\n') + (state.images.length ? '\n' : ''));
} else if (command === 'manifest' && args[1] === 'inspect') {
  const state = load();
  const reference = args[args.length - 1];
  const image = findImage(state, reference);
  const manifest = state.manifests?.[reference] || state.manifests?.[image ? `${image.repository}:${image.tag}` : ''] || (image ? { digest: image.digest || `sha256:${image.id}`, configDigest: image.id } : null);
  if (!manifest) fail(`no such manifest: ${reference}`);
  out(JSON.stringify([{
    Descriptor: { mediaType: 'application/vnd.oci.image.index.v1+json', digest: manifest.digest, platform: { os: image?.os || 'linux', architecture: image?.architecture || 'amd64' } },
    SchemaV2Manifest: { config: { digest: manifest.configDigest } },
  }]));
} else if (command === 'pull') {
  const state = load();
  const reference = args[args.length - 1];
  if (state.failPull?.[reference]) { const message = state.failPull[reference]; delete state.failPull[reference]; save(state); fail(`Error response from daemon: pull access denied for ${reference}: ${message}`); }
  let image = findImage(state, reference);
  if (!image) {
    const [repository, tag = 'latest'] = reference.includes(':') && !reference.includes('/') || reference.lastIndexOf(':') > reference.lastIndexOf('/') ? [reference.slice(0, reference.lastIndexOf(':')), reference.slice(reference.lastIndexOf(':') + 1)] : [reference, 'latest'];
    image = { id: `sha256:pulled-${reference.replace(/[^A-Za-z0-9]/g, '-')}`, repository, tag, size: '80MB', createdAt: 'now', os: 'linux', architecture: 'amd64', digest: `sha256:remote-${reference.replace(/[^A-Za-z0-9]/g, '-')}`, repoDigests: [] };
    state.images.push(image);
  }
  const manifest = state.manifests?.[reference] || state.manifests?.[`${image.repository}:${image.tag}`];
  if (manifest) { image.id = manifest.configDigest; image.digest = manifest.digest; image.repoDigests = [`${image.repository}@${manifest.digest}`]; }
  else if (!image.repoDigests?.length) image.repoDigests = [`${image.repository}@${image.digest}`];
  out(`${reference}: Pulled\n`);
  save(state);
} else if (command === 'volume') {
  const state = load();
  const sub = args[1];
  if (sub === 'ls') {
    out((state.volumes || []).map(volume => JSON.stringify({ Name: volume.name, Driver: volume.driver || 'local', Mountpoint: volume.mountpoint || `/var/lib/docker/volumes/${volume.name}/_data` })).join('\n') + (state.volumes?.length ? '\n' : ''));
  } else if (sub === 'inspect') {
    const volume = (state.volumes || []).find(item => item.name === args[2]);
    if (!volume) fail(`Error response from daemon: No such volume: ${args[2]}`);
    out(JSON.stringify([{ Name: volume.name, Driver: volume.driver || 'local', Mountpoint: volume.mountpoint || `/var/lib/docker/volumes/${volume.name}/_data`, CreatedAt: volume.createdAt || '2026-01-01T00:00:00Z', Scope: volume.scope || 'local', Labels: volume.labels || {} }]));
  } else if (sub === 'create') {
    const name = args[args.length - 1];
    state.volumes = state.volumes || [];
    if (state.volumes.some(item => item.name === name)) fail(`Error response from daemon: volume with name ${name} already exists`);
    state.volumes.push({ name, driver: 'local', mountpoint: `/var/lib/docker/volumes/${name}/_data`, createdAt: new Date().toISOString(), scope: 'local', labels: {} });
    out(name + '\n'); save(state);
  } else if (sub === 'rm') {
    for (const name of args.slice(2)) {
      if (!state.volumes?.some(item => item.name === name)) fail(`Error response from daemon: no such volume: ${name}`);
      if (state.protectVolumes?.includes(name)) fail(`Error response from daemon: remove ${name}: volume is in use - [abc]`);
      if (state.containers.some(container => (container.mounts || []).some(mount => mount.Type === 'volume' && mount.Source === name))) fail(`Error response from daemon: remove ${name}: volume is in use - [abc]`);
      state.volumes = state.volumes.filter(item => item.name !== name);
      delete state.volumeData?.[name];
      out(name + '\n');
    }
    save(state);
  } else fail(`docker volume ${sub}: not supported`);
} else if (command === 'network') {
  const state = load();
  const sub = args[1];
  if (sub === 'ls') {
    out((state.networks || []).map(network => JSON.stringify({ ID: network.id, Name: network.name, Driver: network.driver || 'bridge', Scope: network.scope || 'local' })).join('\n') + (state.networks?.length ? '\n' : ''));
  } else if (sub === 'inspect') {
    const network = (state.networks || []).find(item => item.id === args[2] || item.name === args[2]);
    if (!network) fail(`Error response from daemon: network ${args[2]} not found`);
    const attached = {};
    for (const container of state.containers) if (container.networks && Object.hasOwn(container.networks, network.name)) attached[container.id] = { Name: container.name };
    out(JSON.stringify([{ Id: network.id, Name: network.name, Driver: network.driver || 'bridge', Scope: network.scope || 'local', Internal: Boolean(network.internal), Attachable: Boolean(network.attachable), IPAM: { Config: (network.subnets || [network.subnet || '172.18.0.0/16']).map(subnet => ({ Subnet: subnet })) }, Labels: network.labels || {}, Containers: attached }]));
  } else if (sub === 'create') {
    let driver = 'bridge';
    const driverIndex = args.indexOf('--driver');
    if (driverIndex >= 0) driver = args[driverIndex + 1];
    const name = args[args.length - 1];
    state.networks = state.networks || [];
    if (state.networks.some(item => item.name === name)) fail(`Error response from daemon: network with name ${name} already exists`);
    state.networks.push({ id: `net-${name}`, name, driver, scope: 'local', internal: false, attachable: false, subnet: '172.20.0.0/16', labels: {} });
    out(`sha256:${name}\n`); save(state);
  } else if (sub === 'rm') {
    for (const id of args.slice(2)) {
      const network = (state.networks || []).find(item => item.id === id || item.name === id);
      if (!network) fail(`Error response from daemon: network ${id} not found`);
      if (['bridge', 'host', 'none'].includes(network.name)) fail(`Error response from daemon: ${network.name} is a pre-defined network and cannot be removed`);
      if (state.containers.some(container => container.networks && Object.hasOwn(container.networks, network.name))) fail(`Error response from daemon: network ${network.name} has active endpoints`);
      state.networks = state.networks.filter(item => item !== network);
      out(network.id + '\n');
    }
    save(state);
  } else fail(`docker network ${sub}: not supported`);
} else if (command === 'logs') {
  const state = load();
  const id = args[args.length - 1];
  const item = findContainer(state, id);
  if (!item) fail(`Error response from daemon: No such container: ${id}`);
  out(item.logs ?? '');
} else if (['start', 'stop', 'restart', 'pause', 'unpause', 'kill'].includes(command)) {
  const state = load();
  const id = args[args.length - 1];
  const item = findContainer(state, id);
  if (!item) fail(`Error response from daemon: No such container: ${id}`);
  if (command === 'start' || command === 'restart' || command === 'unpause') { item.state = 'running'; item.status = command === 'restart' ? 'Up 1 second' : 'Up 1 second'; }
  else if (command === 'stop') { item.state = 'exited'; item.status = 'Exited (0) 1 second ago'; }
  else if (command === 'pause') { item.state = 'paused'; item.status = 'Up 1 minute (Paused)'; }
  else if (command === 'kill') { item.state = 'exited'; item.status = 'Exited (137) 1 second ago'; }
  out(id + '\n'); save(state);
} else if (command === 'rm') {
  const state = load();
  const id = args[args.length - 1];
  const item = findContainer(state, id);
  if (!item) fail(`Error response from daemon: No such container: ${id}`);
  state.containers = state.containers.filter(container => container !== item);
  out(id + '\n'); save(state);
} else if (command === 'run') {
  const state = load();
  const mountArg = args.find(arg => arg.startsWith('type=volume,source=')) || args.find(arg => arg.startsWith('type=bind,source=')) || '';
  const mountIndex = args.indexOf('--mount');
  const mount = mountIndex >= 0 ? args[mountIndex + 1] : mountArg;
  const source = /source=([^,]+)/.exec(mount)?.[1] || '';
  const target = /target=([^,]+)/.exec(mount)?.[1] || '/target';
  const tarIndex = args.indexOf('tar');
  const tarArgs = tarIndex >= 0 ? args.slice(tarIndex + 1) : [];
  if (!tarIndex || !source) fail('fake docker run only supports tar volume backup/restore');
  const temp = fs.mkdtempSync(path.join(os.tmpdir(), 'dockdog-fake-volume-'));
  try {
    if (tarArgs.includes('-czf')) {
      const data = source.startsWith('/') ? null : (state.volumeData?.[source] || {});
      if (source.startsWith('/')) {
        const result = spawnSync('tar', ['-czf', '-', '-C', source, '.'], { maxBuffer: 64 * 1024 * 1024 });
        if (result.status !== 0) fail(String(result.stderr || 'tar failed'));
        process.stdout.write(result.stdout);
      } else {
        const entries = Object.entries(data);
        if (!entries.length) entries.push(['.dockdog-placeholder', '']);
        for (const [name, content] of entries) {
          const destination = path.join(temp, name);
          fs.mkdirSync(path.dirname(destination), { recursive: true });
          fs.writeFileSync(destination, String(content));
        }
        const archive = path.join(os.tmpdir(), `dockdog-fake-${Date.now()}-${Math.random().toString(16).slice(2)}.tgz`);
        try {
          const result = spawnSync('tar', ['-czf', archive, '-C', temp, '.'], { maxBuffer: 64 * 1024 * 1024 });
          if (result.status !== 0) fail(String(result.stderr || 'tar failed'));
          process.stdout.write(fs.readFileSync(archive));
        } finally { fs.rmSync(archive, { force: true }); }
      }
    } else if (tarArgs.includes('-xz')) {
      const input = fs.readFileSync(0);
      const result = spawnSync('tar', ['-xz', '-C', temp], { input, maxBuffer: 64 * 1024 * 1024 });
      if (result.status !== 0) fail(String(result.stderr || 'tar extract failed'));
      if (!source.startsWith('/')) {
        const data = {};
        const walk = dir => {
          for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
            const full = path.join(dir, entry.name);
            if (entry.isDirectory()) walk(full);
            else data[path.relative(temp, full).split(path.sep).join('/')] = fs.readFileSync(full, 'utf8');
          }
        };
        walk(temp);
        state.volumeData = state.volumeData || {};
        state.volumeData[source] = { ...(state.volumeData[source] || {}), ...data };
        save(state);
      }
    } else fail('unsupported tar mode');
  } finally {
    fs.rmSync(temp, { recursive: true, force: true });
  }
} else if (command === 'login') {
  const registry = args.slice(1).find(arg => !arg.startsWith('-') && args[args.indexOf(arg) - 1] !== '--username');
  const usernameIndex = args.indexOf('--username');
  const username = usernameIndex >= 0 ? args[usernameIndex + 1] : '';
  const password = fs.readFileSync(0, 'utf8').trim();
  const configDir = process.env.DOCKER_CONFIG || path.join(os.homedir(), '.docker');
  fs.mkdirSync(configDir, { recursive: true });
  const configPath = path.join(configDir, 'config.json');
  let config = { auths: {} };
  try { config = JSON.parse(fs.readFileSync(configPath, 'utf8')); } catch {}
  config.auths = config.auths || {};
  config.auths[registry] = { username, auth: Buffer.from(`${username}:${password}`).toString('base64') };
  fs.writeFileSync(configPath, JSON.stringify(config));
  out('Login Succeeded\n');
} else if (command === 'logout') {
  const registry = args.slice(1).find(arg => !arg.startsWith('-'));
  const configDir = process.env.DOCKER_CONFIG || path.join(os.homedir(), '.docker');
  const configPath = path.join(configDir, 'config.json');
  let config = { auths: {} };
  try { config = JSON.parse(fs.readFileSync(configPath, 'utf8')); } catch {}
  if (config.auths) delete config.auths[registry];
  fs.writeFileSync(configPath, JSON.stringify(config));
  out(`Removing login credentials for ${registry}\n`);
} else if (command === 'compose') {
  composeCommand(args.slice(1));
} else if (command === 'exec') {
  const containerId = args.find((arg, index) => index > 0 && !arg.startsWith('-'));
  const state = load();
  if (!findContainer(state, containerId)) fail(`Error response from daemon: No such container: ${containerId}`);
  process.stdout.write('dockdog-fake:/# ');
  let buffer = '';
  process.stdin.setEncoding('utf8');
  process.stdin.on('data', chunk => {
    buffer += chunk;
    let newline;
    while ((newline = buffer.indexOf('\n')) >= 0) {
      const line = buffer.slice(0, newline).replace(/\r$/, '');
      buffer = buffer.slice(newline + 1);
      const trimmed = line.trim();
      if (trimmed === 'exit') { process.stdout.write('exit\n'); process.exit(0); }
      if (trimmed.startsWith('echo ')) process.stdout.write(trimmed.slice(5) + '\n');
      else if (trimmed === 'pwd') process.stdout.write('/app\n');
      else if (trimmed === 'ls') process.stdout.write('app  data\n');
      else if (trimmed) process.stdout.write(`sh: ${trimmed}: not found\n`);
      process.stdout.write('dockdog-fake:/# ');
    }
  });
  process.stdin.on('end', () => process.exit(0));
} else {
  fail(`fake docker: unsupported command: ${args.join(' ')}`);
}
