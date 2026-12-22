import { Description, Label, ListBox, Select } from '@heroui/react'
import type { UpdateSourceOption } from '@/api/system'
import type { SystemUpdateController } from '@/hooks/useSystemUpdate'
import { useI18n } from '@/hooks/useI18n'

const fallbackSources: UpdateSourceOption[] = [
  { id: 'upstream', label: 'Upstream', github_repository: 'caigee-cmd/cli2api', image_repository: 'ghcr.io/caigee-cmd/cli2api' },
  { id: 'fork', label: 'Personal fork', github_repository: 'guyu233/cli2api', image_repository: 'ghcr.io/guyu233/cli2api' },
]

function sourceName(source: UpdateSourceOption, t: ReturnType<typeof useI18n>['t']) {
  return source.id === 'fork' ? t('updateSourceFork') : t('updateSourceUpstream')
}

/** Trusted source selector. It only renders server-provided source ids; the
 * backend rejects unknown ids and owns the repository/image mapping. */
export function UpdateSourceSelector({ update }: { update: SystemUpdateController }) {
  const { t } = useI18n()
  const info = update.info
  const options = info?.sources?.length ? info.sources : fallbackSources
  const selected = info?.source || 'upstream'
  const current = options.find((option) => option.id === selected) || options[0]
  const locked = Boolean(update.busy || update.readyToApply || update.sourceBusy)
  const disabled = !info?.source_configurable || !info.agent?.available || locked
  return (
    <div className="border-b border-separator px-5 py-4">
      <div className="grid gap-4 sm:grid-cols-[minmax(0,1fr)_minmax(220px,320px)] sm:items-center">
        <div className="min-w-0">
          <h4 className="font-medium">{t('updateSourceTitle')}</h4>
          <p className="mt-1 text-caption leading-5 text-muted">{t('updateSourceHint')}</p>
          {current ? (
            <div className="mt-2 flex flex-wrap gap-x-3 gap-y-1 text-caption text-muted">
              <span className="mono">{current.github_repository}</span>
              <span className="mono">{current.image_repository}</span>
            </div>
          ) : null}
        </div>
        <div>
          <Select
            fullWidth
            aria-label={t('updateSourceTitle')}
            value={selected}
            isDisabled={disabled}
            onChange={(value) => {
              if (typeof value === 'string' && value && value !== selected) void update.changeSource(value)
            }}
          >
            <Select.Trigger className="items-center">
              <Select.Value className="min-w-0 truncate" />
              <Select.Indicator />
            </Select.Trigger>
            <Select.Popover>
              <ListBox>
                {options.map((option) => (
                  <ListBox.Item key={option.id} id={option.id} textValue={`${sourceName(option, t)} ${option.github_repository}`}>
                    <div className="flex min-w-0 flex-col gap-0.5">
                      <Label>{sourceName(option, t)}</Label>
                      <span className="mono text-caption font-normal text-muted">{option.github_repository}</span>
                    </div>
                    <ListBox.ItemIndicator />
                  </ListBox.Item>
                ))}
              </ListBox>
            </Select.Popover>
          </Select>
          {!info?.source_configurable && info?.agent?.available ? (
            <Description className="mt-2 text-caption leading-5 text-warning">{t('updateSourceUnsupported')}</Description>
          ) : locked ? (
            <Description className="mt-2 text-caption leading-5 text-muted">{t('updateSourceLocked')}</Description>
          ) : null}
        </div>
      </div>
    </div>
  )
}