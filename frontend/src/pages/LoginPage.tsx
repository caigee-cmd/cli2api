import { useRef, useState } from 'react'
import { Navigate, useLocation, useNavigate } from 'react-router-dom'
import { Button, Card, InputGroup, Label, TextField, Toolbar, Tooltip } from '@heroui/react'
import { ArrowRight } from '@phosphor-icons/react/dist/csr/ArrowRight'
import { Eye } from '@phosphor-icons/react/dist/csr/Eye'
import { EyeSlash } from '@phosphor-icons/react/dist/csr/EyeSlash'
import { Globe } from '@phosphor-icons/react/dist/csr/Globe'
import { Moon } from '@phosphor-icons/react/dist/csr/Moon'
import { Sun } from '@phosphor-icons/react/dist/csr/Sun'
import { BrandMark } from '@/components/BrandMark'
import { InflightLiveCard } from '@/components/overview/InflightLiveCard'
import { PageAlert } from '@/components/ui/PageAlert'
import { useI18n } from '@/hooks/useI18n'
import { useApiKey } from '@/hooks/useApiKey'
import { useOverview } from '@/hooks/useOverview'
import { useTheme } from '@/hooks/useTheme'
import { isUnauthorized } from '@/api/client'
import { useGsapReveal } from '@/hooks/useGsapReveal'

export function LoginPage() {
  const { t, lang, setLang } = useI18n()
  const { apiKey, setApiKey } = useApiKey()
  const { overview, refresh } = useOverview()
  const { theme, toggleTheme } = useTheme()
  const [password, setPassword] = useState('')
  const [showPassword, setShowPassword] = useState(false)
  const [busy, setBusy] = useState(false)
  const [message, setMessage] = useState('')
  const navigate = useNavigate()
  const location = useLocation()
  const from = (location.state as { from?: string } | null)?.from || '/'
  const pageRef = useRef<HTMLElement>(null)
  useGsapReveal(pageRef, 'login')

  if (overview && apiKey && !busy) return <Navigate to={from === '/login' ? '/' : from} replace />

  async function submitLogin() {
    const next = password.trim()
    if (!next) {
      setMessage(t('loginNeedKey'))
      return
    }
    setBusy(true)
    setMessage('')
    try {
      // Validate before storing so a failed login never leaves a bad key in
      // localStorage; the provider marks this key loaded so setting it does
      // not trigger a duplicate overview request.
      await refresh(next)
      setApiKey(next)
      navigate(from === '/login' ? '/' : from, { replace: true })
    } catch (error) {
      setMessage(isUnauthorized(error) ? t('loginBadKey') : error instanceof Error ? error.message : String(error))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="relative min-h-dvh overflow-hidden bg-background text-foreground">
      <div className="absolute inset-x-0 top-0 h-px bg-border" />
      <main ref={pageRef} className="relative z-10 mx-auto grid min-h-dvh w-full max-w-[1480px] lg:grid-cols-[minmax(0,1fr)_minmax(380px,30rem)]">
        <section className="flex min-h-[52vh] flex-col px-5 py-6 sm:px-8 sm:py-8 lg:min-h-dvh lg:px-8 lg:py-10 xl:px-10">
          <header className="flex items-center justify-between gap-4">
            <div className="flex items-center gap-3">
              <BrandMark size={36} />
              <div>
                <div className="font-semibold">CLI2API</div>
                <div className="text-caption text-muted">{t('controlPlane')}</div>
              </div>
            </div>
            <Toolbar isAttached>
              <Tooltip>
                <Tooltip.Trigger role="none" tabIndex={-1}>
                  <Button isIconOnly size="sm" variant="ghost" onPress={() => setLang(lang === 'zh' ? 'en' : 'zh')} aria-label={lang === 'zh' ? 'English' : '中文'}>
                    <Globe size={15} />
                  </Button>
                </Tooltip.Trigger>
                <Tooltip.Content>{lang === 'zh' ? 'English' : '中文'}</Tooltip.Content>
              </Tooltip>
              <Tooltip>
                <Tooltip.Trigger role="none" tabIndex={-1}>
                  <Button isIconOnly size="sm" variant="ghost" onPress={toggleTheme} aria-label={theme === 'dark' ? 'Light mode' : 'Dark mode'}>
                    {theme === 'dark' ? <Sun size={15} /> : <Moon size={15} />}
                  </Button>
                </Tooltip.Trigger>
                <Tooltip.Content>{theme === 'dark' ? 'Light mode' : 'Dark mode'}</Tooltip.Content>
              </Tooltip>
            </Toolbar>
          </header>

          <div className="my-auto w-full py-8 lg:py-10">
            <InflightLiveCard t={t} defaultExpanded forceMockDemo bare live={null} mockPace={0.45} />
          </div>

          <footer className="hidden items-center justify-between text-caption text-muted lg:flex">
            <span>{t('loginHint')}</span>
            <span>{t('routesHint')}</span>
          </footer>
        </section>

        <section className="flex items-center px-5 py-10 sm:px-8 lg:px-8 xl:px-10">
          <Card data-gsap-reveal variant="transparent" className="w-full bg-transparent p-0 shadow-none">
            <form onSubmit={(event) => { event.preventDefault(); void submitLogin() }}>
              <Card.Header className="px-2 py-6 sm:px-4">
                <div className="flex min-w-0 items-center gap-3">
                  <BrandMark size={28} loading={busy} />
                  <div>
                    <Card.Title className="text-title">{t('loginFormTitle')}</Card.Title>
                    <Card.Description className="mt-1">{t('loginDesc')}</Card.Description>
                  </div>
                </div>
              </Card.Header>
              <Card.Content className="space-y-5 px-6 py-7 sm:px-8 sm:py-8">
                <TextField name="console-password" className="w-full" isInvalid={Boolean(message)}>
                  <Label>{t('loginPassword')}</Label>
                  <InputGroup>
                    <InputGroup.Input
                      id="console-password"
                      type={showPassword ? 'text' : 'password'}
                      value={password}
                      onChange={(event) => setPassword(event.target.value)}
                      placeholder={t('loginPasswordPh')}
                      autoComplete="current-password"
                      autoFocus
                      aria-label={t('loginPassword')}
                      spellCheck={false}
                    />
                    <InputGroup.Suffix>
                      <Button
                        isIconOnly
                        size="sm"
                        variant="ghost"
                        type="button"
                        aria-label={showPassword ? t('hidePassword') : t('showPassword')}
                        onPress={() => setShowPassword((value) => !value)}
                      >
                        {showPassword ? <EyeSlash size={16} /> : <Eye size={16} />}
                      </Button>
                    </InputGroup.Suffix>
                  </InputGroup>
                </TextField>
                {message ? <PageAlert title={message} /> : <p className="text-caption text-muted">{t('loginHint')}</p>}
                <Button type="submit" fullWidth size="lg" isPending={busy} onPress={() => void submitLogin()}>
                  {busy ? t('loggingInConsole') : t('loginSubmit')}
                  {!busy ? <ArrowRight size={17} /> : null}
                </Button>
              </Card.Content>
            </form>
          </Card>
        </section>
      </main>
    </div>
  )
}
