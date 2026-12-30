import type { Dict, Lang } from './types'
import { messages as zhMessages } from './messages.zh'

export type { Lang } from './types'

let englishMessages: Dict | undefined
let englishPromise: Promise<Dict> | undefined

export function loadEnglishMessages(): Promise<Dict> {
  if (!englishPromise) {
    englishPromise = import('./messages.en').then(({ messages }) => {
      englishMessages = messages
      return messages
    }).catch((error: unknown) => {
      englishPromise = undefined
      throw error
    })
  }
  return englishPromise
}

function localeMessages(lang: Lang, english = englishMessages): Dict {
  return lang === 'en' ? english ?? zhMessages : zhMessages
}

export function translate(lang: Lang, key: string, vars: Record<string, string | number> = {}, english = englishMessages) {
  const value = localeMessages(lang, english)[key]
  if (typeof value !== 'string') return key
  return value.replace(/\{(\w+)\}/g, (_, name: string) => (vars[name] != null ? String(vars[name]) : `{${name}}`))
}

export function pageCopy(lang: Lang, name: string, english = englishMessages) {
  const pages = localeMessages(lang, english).pages as Record<string, { title: string; desc: string }> | undefined
  return pages?.[name] || { title: name, desc: '' }
}
