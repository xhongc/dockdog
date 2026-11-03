import test from 'node:test'
import assert from 'node:assert/strict'
import { collectAgentAnswers, materializeAgentDraft } from './agentDraft.js'

test('password stays out of the model answers and is added to .env for review', () => {
  const input = collectAgentAnswers([{ key: 'admin_password', type: 'password' }, { key: 'port', type: 'port' }], { admin_password: 's3cret!#', port: '8080' })
  assert.deepEqual(input.values, { admin_password: 'DOCKDOG_SECRET_ADMIN_PASSWORD', port: '8080' })
  assert.equal(JSON.stringify(input.values).includes('s3cret!#'), false)
  assert.equal(materializeAgentDraft({ name: 'app', yaml: 'services: {}', environment: 'PASSWORD=DOCKDOG_SECRET_ADMIN_PASSWORD', override: '' }, input.secrets).environment, 'PASSWORD="s3cret!#"')
})

test('draft cannot proceed when a password marker is missing or misplaced', () => {
  const secrets = { DOCKDOG_SECRET_ADMIN_PASSWORD: 'secret' }
  assert.throws(() => materializeAgentDraft({ yaml: 'services: {}', environment: '', override: '' }, secrets))
  assert.throws(() => materializeAgentDraft({ yaml: 'services: {}', environment: 'PASSWORD="DOCKDOG_SECRET_ADMIN_PASSWORD"', override: '' }, secrets))
  assert.throws(() => materializeAgentDraft({ yaml: 'password: DOCKDOG_SECRET_ADMIN_PASSWORD', environment: 'PASSWORD=DOCKDOG_SECRET_ADMIN_PASSWORD', override: '' }, secrets))
})
