import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { loadEnglishMessages, pageCopy, translate } from '@/i18n/messages'
import type { Dict, Lang } from '@/i18n/types'
import { I18nContext, type I18nContextValue } from './useI18n'

export function I18nProvider({ children }: { children: ReactNode }) {
  const [lang, setLangState] = useState<Lang>(() => {
    try {
      const saved = localStorage.getItem('cli2api_lang')
      return saved === 'en' ? 'en' : 'zh'
    } catch {
      return 'zh'
    }
  })
  const [englishMessages, setEnglishMessages] = useState<Dict>()
  const languageRequest = useRef(0)

  useEffect(() => {
    if (lang !== 'en' || englishMessages) return
    let active = true
    void loadEnglishMessages().then((messages) => {
      if (active) setEnglishMessages(messages)
    }).catch(() => {})
    return () => { active = false }
  }, [lang, englishMessages])

  // Keep the document language in sync with the stored choice on first paint
  // too, not only after a manual switch: assistive technology reads <html lang>.
  useEffect(() => {
    document.documentElement.lang = lang === 'zh' ? 'zh-CN' : 'en'
  }, [lang])

  const commitLanguage = useCallback((resolved: Lang) => {
    try {
      localStorage.setItem('cli2api_lang', resolved)
    } catch {
      /* storage disabled */
    }
    document.documentElement.lang = resolved === 'zh' ? 'zh-CN' : 'en'
    setLangState(resolved)
  }, [])

  const setLang = useCallback((next: Lang) => {
    const resolved = next === 'en' ? 'en' : 'zh'
    const request = ++languageRequest.current
    if (resolved === 'en' && !englishMessages) {
      void loadEnglishMessages().then((messages) => {
        if (request !== languageRequest.current) return
        setEnglishMessages(messages)
        commitLanguage(resolved)
      }).catch(() => {})
      return
    }
    commitLanguage(resolved)
  }, [commitLanguage, englishMessages])

  const value = useMemo<I18nContextValue>(() => ({
    lang,
    setLang,
    t: (key, vars) => translate(lang, key, vars, englishMessages),
    page: (name) => pageCopy(lang, name, englishMessages),
  }), [lang, englishMessages, setLang])

  return <I18nContext.Provider value={value}>{children}</I18nContext.Provider>
}
