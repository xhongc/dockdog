import assert from 'node:assert/strict'
import test from 'node:test'
import { parse } from 'yaml'
import { editComposeService } from './composeService.js'

test('service edits preserve other services and unedited YAML fields', () => {
  const source = 'services:\n  web:\n    image: nginx\n    ports: ["80:80"]\n    healthcheck: {test: ["CMD", "true"]}\n  db:\n    image: postgres\n'
  const result = parse(editComposeService(source, 'web', {
    image: 'nginx:alpine', ports: '- target: 80\n  published: "8080"', environment: 'MODE: production',
  }))
  assert.deepEqual(result.services.web.ports, [{ target: 80, published: '8080' }])
  assert.equal(result.services.web.image, 'nginx:alpine')
  assert.deepEqual(result.services.web.environment, { MODE: 'production' })
  assert.deepEqual(result.services.web.healthcheck, { test: ['CMD', 'true'] })
  assert.equal(result.services.db.image, 'postgres')
  assert.throws(() => editComposeService(source, 'web', { ports: '8080' }), /ports/)
})
