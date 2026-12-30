import { ArrowClockwise } from '@phosphor-icons/react/dist/csr/ArrowClockwise'
import { Globe } from '@phosphor-icons/react/dist/csr/Globe'
import { List } from '@phosphor-icons/react/dist/csr/List'
import { Moon } from '@phosphor-icons/react/dist/csr/Moon'
import { SignOut } from '@phosphor-icons/react/dist/csr/SignOut'
import { Sun } from '@phosphor-icons/react/dist/csr/Sun'
import { Button, Toolbar, Tooltip } from '@heroui/react'
import { useNavigate } from 'react-router-dom'
import { useI18n } from '@/hooks/useI18n'
import { useOverview } from '@/hooks/useOverview'
import { useApiKey } from '@/hooks/useApiKey'
import { useTheme } from '@/hooks/useTheme'

export function AppHeader({
  title,
  desc,
  wide,
  onMenu,
}: {
  title: string
  desc: string
  wide?: boolean
  onMenu: () => void
}) {
  const { lang, setLang, t } = useI18n()
  const { loading, refresh, overview } = useOverview()
  const { signOut } = useApiKey()
  const { theme, toggleTheme } = useTheme()
  const navigate = useNavigate()
  const ready = Boolean(overview?.worker?.ok)

  return (
    <header className="relative z-20 shrink-0 border-b border-separator bg-background">
      <div className={wide
        ? 'flex w-full items-center gap-4 px-3 py-2 sm:px-4 lg:px-5'
        : 'mx-auto flex w-full max-w-[1480px] items-center gap-4 px-4 py-2 sm:px-6 lg:px-8'}>
        <Button isIconOnly size="sm" variant="ghost" className="lg:hidden" onPress={onMenu} onClick={onMenu} aria-label={t('menu')}>
          <List size={17} />
        </Button>

        <div className="min-w-0 flex-1">
          <div className="flex min-w-0 items-baseline gap-3">
            <span className="status-dot translate-y-[-1px]" data-state={ready ? 'ok' : 'danger'} />
            <h1 className="truncate text-title font-semibold">{title}</h1>
            <p className="hidden truncate text-body text-muted xl:block">{desc}</p>
          </div>
        </div>

        <Toolbar isAttached>
          <Tooltip>
            <Tooltip.Trigger role="none" tabIndex={-1}>
              <Button isIconOnly size="sm" variant="ghost" isPending={loading} onPress={() => void refresh().catch(() => undefined)} aria-label={t('refresh')}>
                <ArrowClockwise size={15} />
              </Button>
            </Tooltip.Trigger>
            <Tooltip.Content>{t('refresh')}</Tooltip.Content>
          </Tooltip>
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
          <Tooltip>
            <Tooltip.Trigger role="none" tabIndex={-1}>
              <Button
                isIconOnly
                size="sm"
                variant="ghost"
                onPress={() => {
                  signOut()
                  navigate('/login', { replace: true })
                }}
                aria-label={t('signOut')}
              >
                <SignOut size={15} />
              </Button>
            </Tooltip.Trigger>
            <Tooltip.Content>{t('signOut')}</Tooltip.Content>
          </Tooltip>
        </Toolbar>
      </div>
    </header>
  )
}
