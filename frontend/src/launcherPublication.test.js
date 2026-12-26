import test from 'node:test'
import assert from 'node:assert/strict'
import { deploymentPublicationDraft } from './launcherPublication.js'

test('prefills a single valid deployment address using the current host', () => {
  assert.deepEqual(deploymentPublicationDraft('music', [
    'not a URL',
    'ftp://localhost:8000',
    'https://localhost:8443',
    'https://127.0.0.1:8443',
  ], '[::1]'), {
    publish: true,
    name: 'music',
    url: 'https://[::1]:8443/',
    addresses: ['https://[::1]:8443/'],
  })
})

test('leaves the URL editable when there are multiple candidates or none', () => {
  const draft = deploymentPublicationDraft('music', ['http://localhost:8080', 'http://localhost:8081'], 'nas.local')
  assert.equal(draft.url, '')
  assert.deepEqual(draft.addresses, ['http://nas.local:8080/', 'http://nas.local:8081/'])
  assert.equal(deploymentPublicationDraft('music', [], 'nas.local').url, '')
})
