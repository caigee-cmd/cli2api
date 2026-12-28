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
