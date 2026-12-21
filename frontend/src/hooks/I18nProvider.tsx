import { useMemo, useState, type ReactNode } from 'react'
import { pageCopy, translate, type Lang } from '@/i18n/messages'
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

  const value = useMemo<I18nContextValue>(() => ({
    lang,
    setLang: (next) => {
      const resolved = next === 'en' ? 'en' : 'zh'
      try {
        localStorage.setItem('cli2api_lang', resolved)
      } catch {
        /* storage disabled */
      }
      document.documentElement.lang = resolved === 'zh' ? 'zh-CN' : 'en'
      setLangState(resolved)
    },
    t: (key, vars) => translate(lang, key, vars),
    page: (name) => pageCopy(lang, name),
  }), [lang])

  return <I18nContext.Provider value={value}>{children}</I18nContext.Provider>
}
