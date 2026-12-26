import translations from './translations.json' with { type: 'json' }

export const languages = { 'zh-CN': '简体中文', 'zh-TW': '繁體中文', en: 'English' }
const storageKey = 'dockdog.language'

export function detectLanguage(preferences) {
  for (const language of preferences) {
    if (/^zh-(?:hant|tw|hk|mo)(?:-|$)/i.test(language)) return 'zh-TW'
    if (/^zh(?:-|$)/i.test(language)) return 'zh-CN'
    if (/^en(?:-|$)/i.test(language)) return 'en'
  }
  return 'zh-CN'
}

function initialLanguage() {
  try {
    const saved = globalThis.localStorage?.getItem(storageKey)
    if (Object.hasOwn(languages, saved)) return saved
  } catch {}
  return detectLanguage(globalThis.navigator?.languages || [])
}

export const language = initialLanguage()

export function changeLanguage(next) {
  if (!Object.hasOwn(languages, next) || next === language) return
  localStorage.setItem(storageKey, next)
  location.reload()
}

export function translate(locale, message, ...values) {
  const variants = Object.hasOwn(translations, message) ? translations[message] : undefined
  const localized = (locale === 'en' ? variants?.[0] : locale === 'zh-TW' ? variants?.[1] : null) ?? message
  return localized.replace(/\{(\d+)\}/g, (placeholder, index) => values[index] ?? placeholder)
}

export const t = (message, ...values) => translate(language, message, ...values)
