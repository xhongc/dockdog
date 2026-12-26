import test from 'node:test'
import assert from 'node:assert/strict'
import { launcherAddressSuggestions } from './launcherPublication.js'

test('suggests distinct host TCP mappings for running containers', () => {
  const containers = [
    { state: 'running', ports: '0.0.0.0:8080->80/tcp, [::]:8080->80/tcp, 0.0.0.0:8443->443/tcp, 53/tcp, 0.0.0.0:5353->53/udp' },
    { state: 'exited', ports: '0.0.0.0:9000->80/tcp' },
  ]
  assert.deepEqual(launcherAddressSuggestions(containers, '[::1]'), [
    'http://[::1]:8080/',
    'https://[::1]:8443/',
  ])
})
