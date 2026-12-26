import assert from 'node:assert/strict'
import test from 'node:test'
import { detectLanguage, translate } from './i18n.js'

test('detects supported browser language variants in preference order', () => {
  assert.equal(detectLanguage(['fr-FR', 'zh-Hant-HK', 'en']), 'zh-TW')
  assert.equal(detectLanguage(['en-US', 'zh-CN']), 'en')
  assert.equal(detectLanguage(['zh-Hans-SG']), 'zh-CN')
  assert.equal(detectLanguage(['de']), 'zh-CN')
})

test('translates interface text while preserving inserted values and unknown messages', () => {
  assert.equal(translate('en', '强制终止容器 {0}？', 'media-{1}'), 'Force stop container media-{1}?')
  assert.equal(translate('zh-TW', '网络'), '網路')
  assert.equal(translate('zh-CN', '网络'), '网络')
  assert.equal(translate('en', 'Docker reported a custom error'), 'Docker reported a custom error')
})
