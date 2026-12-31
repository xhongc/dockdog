import fs from 'node:fs'
import path from 'node:path'
import { execFileSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')

export default async function globalSetup() {
  const tempDir = path.join(root, 'e2e', '.tmp')
  fs.mkdirSync(tempDir, { recursive: true })
  fs.chmodSync(path.join(root, 'e2e', 'support', 'fake-docker.mjs'), 0o755)
  if (process.env.E2E_SKIP_WEB_BUILD !== '1') {
    execFileSync('npm', ['run', 'build'], { cwd: root, stdio: 'inherit' })
  }
  execFileSync('go', ['build', '-o', path.join(tempDir, 'dockdog'), '.'], { cwd: root, stdio: 'inherit' })
}
