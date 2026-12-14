import { Input, NumberField, TextArea } from '@heroui/react'
import { FilterSelect } from '@/components/ui/FilterSelect'
import { FormRow } from '@/components/ui/FormRow'

type Translate = (key: string, vars?: Record<string, string | number>) => string

export type UsageQueryDraft = {
  template: string
  script: string
  accessToken: string
  userID: string
  timeout: number
}

export const emptyUsageQuery: UsageQueryDraft = {
  template: 'off',
  script: '',
  accessToken: '',
  userID: '',
  timeout: 10,
}

const templateIDs = [
  'off',
  'generic',
  'newapi-token',
  'newapi',
  'sub2api',
  'billing',
  'siliconflow',
  'openrouter',
  'custom',
] as const

const templateLabel: Record<(typeof templateIDs)[number], string> = {
  off: 'customUsageOff',
  generic: 'customUsageGeneric',
  'newapi-token': 'customUsageNewAPIToken',
  newapi: 'customUsageNewAPI',
  sub2api: 'customUsageSub2API',
  billing: 'customUsageBilling',
  siliconflow: 'customUsageSiliconFlow',
  openrouter: 'customUsageOpenRouter',
  custom: 'customUsageCustom',
}

export function UsageQueryFields({
  draft,
  onChange,
  t,
  disabled,
  tokenPlaceholder,
}: {
  draft: UsageQueryDraft
  onChange: (next: UsageQueryDraft) => void
  t: Translate
  disabled?: boolean
  tokenPlaceholder?: string
}) {
  return (
    <div className="flex flex-col gap-4">
      <p className="text-caption leading-5 text-muted">{t('customUsageHint')}</p>
      <FilterSelect
        className="w-full min-w-0"
        ariaLabel={t('customUsageTemplate')}
        value={draft.template}
        isDisabled={disabled}
        onChange={(template) => onChange({ ...draft, template })}
        options={templateIDs.map((id) => ({ id, label: t(templateLabel[id]) }))}
      />
      {draft.template === 'newapi' ? (
        <>
          <FormRow label={t('customUsageAccessToken')}>
            <Input
              type="password"
              value={draft.accessToken}
              onChange={(event) => onChange({ ...draft, accessToken: event.target.value })}
              placeholder={tokenPlaceholder || t('customUsageAccessTokenPh')}
              aria-label={t('customUsageAccessToken')}
              disabled={disabled}
            />
          </FormRow>
          <FormRow label={t('customUsageUserID')}>
            <Input
              value={draft.userID}
              onChange={(event) => onChange({ ...draft, userID: event.target.value })}
              aria-label={t('customUsageUserID')}
              disabled={disabled}
            />
          </FormRow>
        </>
      ) : null}
      {draft.template === 'custom' ? (
        <FormRow label={t('customUsageScript')}>
          <TextArea
            className="min-h-36 font-mono text-caption leading-5"
            value={draft.script}
            onChange={(event) => onChange({ ...draft, script: event.target.value })}
            placeholder={t('customUsageScriptPh')}
            aria-label={t('customUsageScript')}
            disabled={disabled}
          />
        </FormRow>
      ) : null}
      {draft.template !== 'off' ? (
        <FormRow label={t('customUsageTimeout')}>
          <NumberField
            value={draft.timeout}
            onChange={(value) => onChange({ ...draft, timeout: value ?? 10 })}
            minValue={1}
            maxValue={60}
            isDisabled={disabled}
          >
            <NumberField.Group>
              <NumberField.DecrementButton />
              <NumberField.Input aria-label={t('customUsageTimeout')} />
              <NumberField.IncrementButton />
            </NumberField.Group>
          </NumberField>
        </FormRow>
      ) : null}
    </div>
  )
}

export function usageQueryPayload(draft: UsageQueryDraft) {
  return {
    enabled: draft.template !== 'off',
    template: draft.template === 'off' ? 'off' : draft.template,
    script: draft.template === 'custom' ? draft.script : '',
    access_token: draft.accessToken.trim(),
    user_id: draft.userID.trim(),
    timeout_seconds: draft.timeout || 10,
  }
}
