export function isQoderProvider(provider?: string) {
  const value = String(provider || '').toLowerCase()
  return !value || value === 'qoder' || value === 'qoder-global' || value === 'qoder-cn'
}

export function isWorkBuddyProvider(provider?: string) {
  return String(provider || '').toLowerCase() === 'workbuddy'
}

export function isTraeProvider(provider?: string) {
  return String(provider || '').toLowerCase() === 'trae'
}

export function isDevinProvider(provider?: string) {
  return String(provider || '').toLowerCase() === 'devin'
}

export function isCommandProvider(provider?: string) {
  return String(provider || '').toLowerCase() === 'command'
}

export function isZhipuProvider(provider?: string) {
  return String(provider || '').toLowerCase() === 'zhipu'
}

export function isQwenworkProvider(provider?: string) {
  return String(provider || '').toLowerCase() === 'qwenwork'
}

export function isKimiProvider(provider?: string) {
  return String(provider || '').toLowerCase() === 'kimi'
}

export function isCodeArtsProvider(provider?: string) {
  return String(provider || '').toLowerCase() === 'codearts'
}

export function isMiniMaxCodeProvider(provider?: string) {
  return String(provider || '').toLowerCase() === 'minimaxcode'
}

export function isOpenCodeProvider(provider?: string) {
  return String(provider || '').toLowerCase() === 'opencode'
}

export function isCustomProvider(provider?: string) {
  return String(provider || '').toLowerCase() === 'custom'
}

export function isFreeMilkProvider(provider?: string) {
  return String(provider || '').toLowerCase() === 'freemilk'
}

export function isDevecoProvider(provider?: string) {
  return String(provider || '').toLowerCase() === 'deveco'
}

export function isKiroProvider(provider?: string) {
  return String(provider || '').toLowerCase() === 'kiro'
}

export function isMetaProvider(provider?: string) {
  const value = String(provider || '').toLowerCase()
  return value === 'meta' || value === 'muse'
}

export function accountProviderFamilyLabel(
  provider: string | undefined,
  t: (key: string) => string,
) {
  const providerID = String(provider || '').toLowerCase()
  if (isWorkBuddyProvider(providerID)) return 'WorkBuddy'
  if (isTraeProvider(providerID)) return 'Trae'
  if (isDevinProvider(providerID)) return 'Devin'
  if (isCommandProvider(providerID)) return 'Command Code'
  if (isZhipuProvider(providerID)) return 'Zhipu GLM'
  if (isQwenworkProvider(providerID)) return 'QwenWork'
  if (isKimiProvider(providerID)) return 'Kimi Code'
  if (isCodeArtsProvider(providerID)) return 'CodeArts'
  if (isMiniMaxCodeProvider(providerID)) return 'MiniMax Code'
  if (isOpenCodeProvider(providerID)) return 'OpenCode'
  if (isCustomProvider(providerID)) return 'Custom API'
  if (isFreeMilkProvider(providerID)) return 'FreeMilk'
  if (isDevecoProvider(providerID)) return 'DevEco Code'
  if (isKiroProvider(providerID)) return 'Kiro'
  if (isMetaProvider(providerID)) return 'Muse (Meta)'
  if (isQoderProvider(providerID)) return 'Qoder'
  return provider || t('account')
}

export function accountProviderLabel(
  provider: string | undefined,
  region: string | undefined,
  t: (key: string) => string,
) {
  const providerID = String(provider || '').toLowerCase()
  const regionID = String(region || '').toLowerCase()
  if (isWorkBuddyProvider(providerID)) {
    return regionID === 'global' ? t('accountTypeWorkBuddyGlobal') : t('accountTypeWorkBuddyCN')
  }
  if (isTraeProvider(providerID)) {
    return t('accountTypeTraeCN')
  }
  if (isDevinProvider(providerID)) {
    return t('accountTypeDevinGlobal')
  }
  if (isCommandProvider(providerID)) {
    return t('accountTypeCommandGlobal')
  }
  if (isZhipuProvider(providerID)) {
    return t('accountTypeZhipuCN')
  }
  if (isQwenworkProvider(providerID)) {
    return regionID === 'cn' ? t('accountTypeQwenworkCN') : t('accountTypeQwenworkGlobal')
  }
  if (isKimiProvider(providerID)) {
    return t('accountTypeKimiCN')
  }
  if (isCodeArtsProvider(providerID)) {
    return t('accountTypeCodeArtsCN')
  }
  if (isMiniMaxCodeProvider(providerID)) {
    return regionID === 'global' ? t('accountTypeMiniMaxCodeGlobal') : t('accountTypeMiniMaxCodeCN')
  }
  if (isOpenCodeProvider(providerID)) {
    return regionID === 'zen' ? t('accountTypeOpenCodeZen') : t('accountTypeOpenCodeGo')
  }
  if (isCustomProvider(providerID)) {
    return t('accountTypeCustomAPI')
  }
  if (isFreeMilkProvider(providerID)) {
    return t('accountTypeFreeMilk')
  }
  if (isDevecoProvider(providerID)) {
    return t('accountTypeDevecoCN')
  }
  if (isKiroProvider(providerID)) {
    return regionID === 'eu-central-1' ? t('accountTypeKiroEU') : t('accountTypeKiroUS')
  }
  if (isMetaProvider(providerID)) {
    return t('accountTypeMetaGlobal')
  }
  if (isQoderProvider(providerID)) {
    return regionID === 'cn' ? t('accountTypeQoderCN') : t('accountTypeQoderGlobal')
  }
  return provider || t('account')
}

// tieredTraeCaps returns the default-tier prompt/output ceilings for read-only
// catalog display. Max-tier values stay on *_max fields; the details modal
// shows default → max ranges itself. Console max_mode overlays are retired.
export type TraeTierCaps = {
  context_length?: number
  prompt_max_tokens?: number
  max_output_tokens?: number
  prompt_max_tokens_max?: number
  max_output_tokens_max?: number
}

export function tieredTraeCaps(model: {
  catalog_context_length?: number
  default_context_length?: number
  context_length?: number
  catalog_context_length_max?: number
  prompt_max_tokens?: number
  prompt_max_tokens_max?: number
  max_output_tokens?: number
  max_output_tokens_max?: number
}): TraeTierCaps {
  const dev = model.catalog_context_length || model.default_context_length || model.context_length || 0
  return {
    context_length: dev,
    prompt_max_tokens: model.prompt_max_tokens,
    max_output_tokens: model.max_output_tokens,
    prompt_max_tokens_max: model.prompt_max_tokens_max,
    max_output_tokens_max: model.max_output_tokens_max,
  }
}
