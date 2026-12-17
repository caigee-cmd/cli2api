import { CopyIcon } from '@/components/motion/CopyIcon'
import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { duration, ease, gsap } from '@/lib/motion'
import { Button, Description, Input, Label, Modal, NumberField, TextArea } from '@heroui/react'
import { ArrowSquareOut, CaretLeft, CaretRight, CheckCircle, FileCode, Key, ShieldCheck, X } from '@phosphor-icons/react'
import { copyText } from '@/lib/clipboard'
import { BrandMark } from '@/components/BrandMark'
import { CaiaiSoftLink } from '@/components/CaiaiSoftLink'
import { ProviderMark } from '@/components/ProviderMark'
import { FilterToggle } from '@/components/ui/FilterToggle'
import { FormRow } from '@/components/ui/FormRow'
import { OptionTiles } from '@/components/ui/OptionTiles'
import { ProviderTileWall, ProviderTileWallSkeleton } from '@/components/account/ProviderTileWall'
import { UsageQueryFields, emptyUsageQuery, usageQueryPayload } from '@/components/account/UsageQueryFields'
import {
  AvailabilityScheduleFields,
  emptyAvailabilitySchedule,
  schedulePayload,
  type AvailabilityScheduleDraft,
} from '@/components/account/AvailabilityScheduleFields'
import { useI18n } from '@/hooks/useI18n'
import {
  createAccount,
  fetchLoginStatus,
  fetchProviders,
  importAccount,
  loginWithPat,
  completeLoginCallback,
  startDeviceLogin,
  type ProviderDescriptor,
} from '@/api/overview'
import { detectImportBundle, kiroRegionOf } from '@/lib/accountImportDetect'
import {
  normalizeWorkbuddyImportBundle,
  summarizeWorkbuddyImportResult,
  type WorkbuddyImportResult,
} from '@/lib/workbuddyImport'

type Props = {
  isOpen: boolean
  onClose: () => void
  onAdded: () => void
}

type TabKey = 'browser' | 'pat' | 'import'
type Step = 'method' | 'login'

type ProviderOption = {
  id: string
  provider: string
  region: string
  descriptor: ProviderDescriptor
}

// Region suffix for descriptors without a dedicated i18n label.
const regionLabels: Record<string, string> = {
  global: 'Global',
  cn: 'CN',
}

// Dedicated i18n labels/hints for known families; unknown provider×region
// combinations fall back to the descriptor, so backend registration alone
// puts a new type on this list.
const labelKeys: Record<string, string> = {
  'qoder-global': 'accountTypeQoderGlobal',
  'qoder-cn': 'accountTypeQoderCN',
  'workbuddy-cn': 'accountTypeWorkBuddyCN',
  'workbuddy-global': 'accountTypeWorkBuddyGlobal',
  'trae-cn': 'accountTypeTraeCN',
  'devin-global': 'accountTypeDevinGlobal',
  'command-global': 'accountTypeCommandGlobal',
  'codex-global': 'accountTypeCodexGlobal',
  'zhipu-cn': 'accountTypeZhipuCN',
  'qwenwork-global': 'accountTypeQwenworkGlobal',
  'qwenwork-cn': 'accountTypeQwenworkCN',
  'kimi-cn': 'accountTypeKimiCN',
  'codearts-cn-north-4': 'accountTypeCodeArtsCN',
  'doubaowork-cn': 'accountTypeDoubaoworkCN',
  'kiro-us-east-1': 'accountTypeKiroUS',
  'kiro-eu-central-1': 'accountTypeKiroEU',
  'meta-global': 'accountTypeMetaGlobal',
  'minimaxcode-cn': 'accountTypeMiniMaxCodeCN',
  'minimaxcode-global': 'accountTypeMiniMaxCodeGlobal',
  'opencode-go': 'accountTypeOpenCode',
  'opencode-zen': 'accountTypeOpenCode',
  'custom-api': 'accountTypeCustomAPI',
  'freemilk-global': 'accountTypeFreeMilk',
  'deveco-cn': 'accountTypeDevecoCN',
}

const hintKeys: Record<string, string> = {
  'qoder-global': 'accountTypeQoderGlobalHint',
  'qoder-cn': 'accountTypeQoderCNHint',
  'workbuddy-cn': 'accountTypeWorkBuddyCNHint',
  'workbuddy-global': 'accountTypeWorkBuddyGlobalHint',
  'trae-cn': 'accountTypeTraeCNHint',
  'devin-global': 'accountTypeDevinGlobalHint',
  'command-global': 'accountTypeCommandGlobalHint',
  'codex-global': 'accountTypeCodexGlobalHint',
  'zhipu-cn': 'accountTypeZhipuCNHint',
  'qwenwork-global': 'accountTypeQwenworkGlobalHint',
  'qwenwork-cn': 'accountTypeQwenworkCNHint',
  'kimi-cn': 'accountTypeKimiCNHint',
  'codearts-cn-north-4': 'accountTypeCodeArtsCNHint',
  'doubaowork-cn': 'accountTypeDoubaoworkCNHint',
  'kiro-us-east-1': 'accountTypeKiroUSHint',
  'kiro-eu-central-1': 'accountTypeKiroEUHint',
  'meta-global': 'accountTypeMetaGlobalHint',
  'minimaxcode-cn': 'accountTypeMiniMaxCodeCNHint',
  'minimaxcode-global': 'accountTypeMiniMaxCodeGlobalHint',
  'opencode-go': 'accountTypeOpenCodeGoHint',
  'opencode-zen': 'accountTypeOpenCodeZenHint',
  'custom-api': 'accountTypeCustomAPIHint',
  'freemilk-global': 'accountTypeFreeMilkHint',
  'deveco-cn': 'accountTypeDevecoCNHint',
}

async function loadProviderOptions(): Promise<ProviderOption[]> {
  const output = await fetchProviders().catch(() => null)
  const descriptors = output?.data || []
  const options: ProviderOption[] = []
  for (const descriptor of descriptors) {
    for (const region of descriptor.regions) {
      options.push({ id: `${descriptor.id}-${region.id}`, provider: descriptor.id, region: region.id, descriptor })
    }
  }
  return options
}

function optionLabel(option: ProviderOption, t: (key: string) => string) {
  const key = labelKeys[option.id]
  if (key) {
    const localized = t(key)
    if (localized !== key) return localized
  }
  const regionLabel = option.descriptor.regions.find((r) => r.id === option.region)?.label || regionLabels[option.region] || ''
  const suffix = option.descriptor.regions.length > 1 && regionLabel ? ` ${regionLabel}` : ''
  return `${option.descriptor.label}${suffix}`.trim()
}

function optionHint(option: ProviderOption | undefined, t: (key: string) => string) {
  if (!option) return ''
  const key = hintKeys[option.id]
  if (!key) return ''
  const localized = t(key)
  return localized === key ? '' : localized
}

function StatusIcon({ phase, busy, tab, forTab }: { phase: Phase; busy: boolean; tab: TabKey; forTab: TabKey }) {
  if (phase === 'done') return <CheckCircle size={16} className="text-success" />
  if (busy && tab === forTab) return <BrandMark size={16} loading />
  return null
}

type Phase = 'idle' | 'busy' | 'polling' | 'done'

const POLL_ATTEMPTS = 90
const POLL_INTERVAL = 2000

export function AddAccountModal({ isOpen, onClose, onAdded }: Props) {
  const { t } = useI18n()
  const [step, setStep] = useState<Step>('method')
  const [tab, setTab] = useState<TabKey>('browser')
  const [accountType, setAccountType] = useState('')
  const [providerOptions, setProviderOptions] = useState<ProviderOption[]>([])
  const [typesLoading, setTypesLoading] = useState(false)
  const [advancedOpen, setAdvancedOpen] = useState(false)
  const [name, setName] = useState('')
  const [maxInFlight, setMaxInFlight] = useState(4)
  const [priority, setPriority] = useState(50)
  const [proxyUrl, setProxyUrl] = useState('')
  const [schedule, setSchedule] = useState<AvailabilityScheduleDraft>(() => emptyAvailabilitySchedule())
  const [pat, setPat] = useState('')
  const [json, setJson] = useState('')
  const [zhipuMode, setZhipuMode] = useState<'payg' | 'coding'>('payg')
  const [zhipuKey, setZhipuKey] = useState('')
  const [zhipuOrganization, setZhipuOrganization] = useState('')
  const [zhipuProject, setZhipuProject] = useState('')
  const [doubaoCookies, setDoubaoCookies] = useState('')
  const [customBaseURL, setCustomBaseURL] = useState('')
  const [customKey, setCustomKey] = useState('')
  const [customProtocol, setCustomProtocol] = useState<'openai' | 'anthropic' | 'responses'>('openai')
  const [customModels, setCustomModels] = useState('')
  const [customUsage, setCustomUsage] = useState(emptyUsageQuery)
  const [phase, setPhase] = useState<Phase>('idle')
  const [message, setMessage] = useState('')
  const [authUrl, setAuthUrl] = useState('')
  const [authCopied, setAuthCopied] = useState(false)
  const [callbackUrl, setCallbackUrl] = useState('')
  const [codexLoginMethod, setCodexLoginMethod] = useState<'cli' | 'chatgpt'>('cli')
  const [kiroLoginMethod, setKiroLoginMethod] = useState<'builder_id' | 'idc' | 'sso' | 'microsoft'>('builder_id')
  const [kiroStartURL, setKiroStartURL] = useState('')
  const stepBody = useRef<HTMLDivElement>(null)
  const stepDesc = useRef<HTMLParagraphElement>(null)
  const prevStep = useRef<Step | null>(null)
  const createdId = useRef<string>('')
  const pollTimer = useRef<number | null>(null)
  const fileInput = useRef<HTMLInputElement>(null)

  function stopPolling() {
    if (pollTimer.current !== null) {
      window.clearTimeout(pollTimer.current)
      pollTimer.current = null
    }
  }

  useEffect(() => {
    return () => stopPolling()
  }, [])

  useEffect(() => {
    if (!isOpen) return
    let cancelled = false
    setTypesLoading(true)
    setProviderOptions([])
    setAccountType('')
    void loadProviderOptions()
      .then((options) => {
        if (cancelled) return
        setProviderOptions(options)
        setAccountType('')
        setTab('browser')
      })
      .finally(() => {
        if (!cancelled) setTypesLoading(false)
      })
    return () => {
      cancelled = true
    }
  }, [isOpen])

  const activeOption = providerOptions.find((option) => option.id === accountType)
  const typesReady = !typesLoading && providerOptions.length > 0
  const showPatTab = activeOption?.descriptor.capabilities?.pat_login !== false
  const showImportTab = activeOption?.descriptor.capabilities?.import_export !== false
  // Command Code has no browser login (a pasted user_… key is the only auth),
  // so the wizard opens on the PAT tab instead of the browser tab.
  const hasBrowserLogin = activeOption?.descriptor.capabilities?.browser_login !== false
  const showCallbackPaste = activeOption?.provider === 'trae' || activeOption?.provider === 'devin' || activeOption?.provider === 'codex' || activeOption?.provider === 'codearts' || activeOption?.provider === 'freemilk' || activeOption?.provider === 'deveco'
  const callbackLeadKey = activeOption?.provider === 'freemilk' ? 'freemilkCallbackLead' : activeOption?.provider === 'deveco' ? 'devecoCallbackLead' : 'wizardCallbackLead'
  const callbackPhKey = activeOption?.provider === 'freemilk' ? 'freemilkCallbackPh' : activeOption?.provider === 'deveco' ? 'devecoCallbackPh' : 'wizardCallbackPh'
  const busy = phase === 'busy' || phase === 'polling'
  const settingsLocked = Boolean(createdId.current) || busy
  const isDone = phase === 'done'
  const hint = optionHint(activeOption, t)

  useEffect(() => {
    if (tab === 'pat' && !showPatTab) setTab('browser')
    if (tab === 'import' && !showImportTab) setTab('browser')
  }, [showImportTab, showPatTab, tab])

  useEffect(() => {
    // Providers without a browser login (e.g. Command Code) must not land on an
    // empty browser tab; send the operator to the paste-key tab.
    if (hasBrowserLogin) return
    if (showPatTab) setTab('pat')
    else if (showImportTab) setTab('import')
  }, [hasBrowserLogin, showImportTab, showPatTab])

  function parsedMaxInFlight() {
    if (!Number.isInteger(maxInFlight) || maxInFlight < 1 || maxInFlight > 32) return 4
    return maxInFlight
  }

  function parsedPriority() {
    if (!Number.isInteger(priority) || priority < 1 || priority > 100) return 50
    return priority
  }

  function accountOptions() {
    const window = schedulePayload(schedule)
    return {
      max_inflight: parsedMaxInFlight(),
      priority: parsedPriority(),
      ...(proxyUrl.trim() ? { proxy_url: proxyUrl.trim() } : {}),
      ...((!schedule.alwaysOn || window.available_timezone || window.available_days) ? window : {}),
    }
  }

  function reset() {
    stopPolling()
    setStep('method')
    setTab('browser')
    setAccountType('')
    setProviderOptions([])
    setTypesLoading(false)
    setName('')
    setMaxInFlight(4)
    setPriority(50)
    setProxyUrl('')
    setSchedule(emptyAvailabilitySchedule())
    setPat('')
    setJson('')
    setZhipuMode('payg')
    setZhipuKey('')
    setZhipuOrganization('')
    setZhipuProject('')
    setDoubaoCookies('')
    setCustomBaseURL('')
    setCustomKey('')
    setCustomProtocol('openai')
    setCustomModels('')
    setAdvancedOpen(false)
    setPhase('idle')
    setMessage('')
    setAuthUrl('')
    setAuthCopied(false)
    setCallbackUrl('')
    setCodexLoginMethod('cli')
    createdId.current = ''
  }

  function close() {
    if (busy) return
    reset()
    onClose()
  }

  function finishAndClose() {
    reset()
    onClose()
  }

  useLayoutEffect(() => {
    const body = stepBody.current
    if (!isOpen) prevStep.current = null
    if (!body || !isOpen) return
    const context = gsap.context(() => {
      const media = gsap.matchMedia()
      media.add('(prefers-reduced-motion: reduce)', () => {
        gsap.set(body, { autoAlpha: 1, x: 0, y: 0 })
      })
      media.add('(prefers-reduced-motion: no-preference)', () => {
        // Steps slide in from the side they come from (method → login enters
        // from the right, back enters from the left); the header line rises in
        // with them, after arc's dialog copy swap.
        const previous = prevStep.current
        const direction = previous && previous !== step ? (step === 'login' ? 1 : -1) : 0
        gsap.fromTo(
          body,
          { autoAlpha: 0, x: 20 * direction, y: direction ? 0 : 12 },
          { autoAlpha: 1, x: 0, y: 0, duration: duration.slow, ease: ease.out, overwrite: true },
        )
        if (direction && stepDesc.current) {
          gsap.fromTo(
            stepDesc.current,
            { autoAlpha: 0, y: 6 },
            { autoAlpha: 1, y: 0, duration: duration.base, ease: ease.out, overwrite: true },
          )
        }
      })
    }, body)
    prevStep.current = step
    return () => context.revert()
  }, [isOpen, step])

  function chooseProvider(next: string) {
    if (busy || !typesReady) return
    const option = providerOptions.find((item) => item.id === next)
    setAccountType(next)
    setTab(option?.provider === 'zhipu' || option?.provider === 'doubaowork' ? 'pat' : 'browser')
    setMessage('')
    setStep('login')
  }

  async function ensureAccount(): Promise<string> {
    if (createdId.current) return createdId.current
    if (!activeOption) throw new Error(t('accountTypeHint'))
    const options = accountOptions()
    const account = await createAccount(name.trim() || t('account'), activeOption.provider, activeOption.region, options)
    const id = account?.id || account?.data?.id
    if (!id) throw new Error('create account returned no id')
    createdId.current = id
    return id
  }

  async function runBrowser() {
    setMessage('')
    setAuthUrl('')
    try {
      setPhase('busy')
      const id = await ensureAccount()
      setMessage(t('wizardStartingSession'))
      setPhase('polling')
      const loginMethod = activeOption?.provider === 'codex'
        ? codexLoginMethod
        : activeOption?.provider === 'kiro'
          ? kiroLoginMethod
          : undefined
      const output = await startDeviceLogin(id, loginMethod, kiroLoginMethod === 'idc' ? kiroStartURL.trim() : undefined)
      if (output.authUrl) {
        setAuthUrl(output.authUrl)
      }
      setMessage(t('wizardWaitingBrowser'))
      for (let attempt = 0; attempt < POLL_ATTEMPTS; attempt++) {
        await new Promise((resolve) => { pollTimer.current = window.setTimeout(resolve, POLL_INTERVAL) })
        const status = await fetchLoginStatus(id)
        const login = status.login || {}
        if (login.message) setMessage(login.message)
        if (login.status === 'ok') break
        if (login.status === 'error') throw new Error(login.message || 'login failed')
        if (attempt === POLL_ATTEMPTS - 1) throw new Error(t('wizardLoginTimeout'))
      }
      setPhase('done')
      setMessage(t('wizardAccountReady'))
      onAdded()
      window.setTimeout(finishAndClose, 900)
    } catch (error) {
      setPhase('idle')
      setMessage(error instanceof Error ? error.message : String(error))
    }
  }

  async function runCallback() {
    const pasted = callbackUrl.trim()
    if (!pasted) {
      setMessage(t(callbackPhKey))
      return
    }
    try {
      setPhase('busy')
      const id = await ensureAccount()
      stopPolling()
      await completeLoginCallback(id, pasted)
      setPhase('done')
      setMessage(t('wizardAccountReady'))
      onAdded()
      window.setTimeout(finishAndClose, 900)
    } catch (error) {
      setPhase('polling')
      setMessage(error instanceof Error ? error.message : String(error))
    }
  }

  async function runZhipu() {
    const key = zhipuKey.trim()
    if (!key) { setMessage(t('zhipuKeyRequired')); return }
    if (!activeOption) { setMessage(t('accountTypeHint')); return }
    setMessage('')
    try {
      setPhase('busy')
      const options = accountOptions()
      await importAccount({
        format: 'zhipu-key-v1',
        api_key: key,
        mode: zhipuMode,
        organization: zhipuMode === 'coding' ? zhipuOrganization.trim() : '',
        project: zhipuMode === 'coding' ? zhipuProject.trim() : '',
        name: name.trim() || t('accountTypeZhipuCN'),
        enabled: true,
        provider: activeOption.provider,
        region: activeOption.region,
        max_inflight: options.max_inflight,
        priority: options.priority,
      })
      setPhase('done')
      setMessage(t('wizardAccountReady'))
      onAdded()
      window.setTimeout(finishAndClose, 700)
    } catch (error) {
      setPhase('idle')
      setMessage(error instanceof Error ? error.message : String(error))
    }
  }

  async function runPat() {
    const token = pat.trim()
    if (!token) { setMessage(t('pastePatFirst')); return }
    setMessage('')
    try {
      setPhase('busy')
      const id = await ensureAccount()
      setMessage(t('wizardStartingSession'))
      await loginWithPat(token, id)
      setPhase('done')
      setMessage(t('patDone'))
      onAdded()
      window.setTimeout(finishAndClose, 700)
    } catch (error) {
      setPhase('idle')
      setMessage(error instanceof Error ? error.message : String(error))
    }
  }

  async function runCustom() {
    const baseURL = customBaseURL.trim().replace(/\/+$/, '')
    if (!baseURL) { setMessage(t('customBaseURLRequired')); return }
    if (!activeOption) { setMessage(t('accountTypeHint')); return }
    if (customUsage.template === 'custom' && !customUsage.script.trim()) { setMessage(t('customUsageScript')); return }
    setMessage('')
    try {
      setPhase('busy')
      const options = accountOptions()
      const models = customModels
        .split(/[\n,]/)
        .map((model) => model.trim())
        .filter(Boolean)
      await importAccount({
        format: 'custom-api-v1',
        api_key: customKey.trim(),
        base_url: baseURL,
        protocol: customProtocol,
        models,
        usage_query: usageQueryPayload(customUsage),
        name: name.trim() || t('accountTypeCustomAPI'),
        enabled: true,
        provider: activeOption.provider,
        region: activeOption.region,
        max_inflight: options.max_inflight,
        priority: options.priority,
      })
      setPhase('done')
      setMessage(t('wizardAccountReady'))
      onAdded()
      window.setTimeout(finishAndClose, 700)
    } catch (error) {
      setPhase('idle')
      setMessage(error instanceof Error ? error.message : String(error))
    }
  }

  async function runDoubao() {
    const cookie = doubaoCookies.trim()
    if (!cookie) { setMessage(t('doubaoCookieRequired')); return }
    if (!activeOption) { setMessage(t('accountTypeHint')); return }
    setMessage('')
    try {
      setPhase('busy')
      const options = accountOptions()
      await importAccount({
        format: 'doubaowork-cookie-v1',
        cookie,
        name: name.trim() || t('accountTypeDoubaoworkCN'),
        enabled: true,
        provider: activeOption.provider,
        region: activeOption.region,
        max_inflight: options.max_inflight,
        priority: options.priority,
      })
      setPhase('done')
      setMessage(t('wizardAccountReady'))
      onAdded()
      window.setTimeout(finishAndClose, 900)
    } catch (error) {
      setPhase('idle')
      setMessage(error instanceof Error ? error.message : String(error))
    }
  }

  async function runImport() {
    setMessage('')
    let bundle: any
    try {
      bundle = JSON.parse(json)
    } catch {
      setMessage(t('wizardBadJson'))
      return
    }
    if (Array.isArray(bundle)) {
      if (!bundle.every((entry) => entry && typeof entry === 'object' && !Array.isArray(entry))) {
        setMessage(t('wizardBadJson'))
        return
      }
      bundle = { accounts: bundle }
    }
    if (!bundle || typeof bundle !== 'object') {
      setMessage(t('wizardBadJson'))
      return
    }
    if (!activeOption) { setMessage(t('accountTypeHint')); return }
    const detected = detectImportBundle(bundle)
    const provider = detected.provider || activeOption.provider
    if (provider === 'qoder' && (typeof bundle.user_blob !== 'string' || typeof bundle.machine_id !== 'string')) {
      setMessage(t('wizardBadJson'))
      return
    }
    const options = accountOptions()
    let payload: Record<string, unknown>
    if (provider === 'kiro') {
      const email = typeof bundle.email === 'string' ? bundle.email.trim() : ''
      const nickname = typeof bundle.nickname === 'string' ? bundle.nickname.trim() : ''
      const detectedRegion = kiroRegionOf(bundle)
      // provider on a Kiro credential is the IdP (Github, BuilderId), not the
      // account family. Keep it inside the credential instead of overwriting it.
      const { provider: credentialProvider, accounts: wrapped, ...rest } = bundle
      const accounts = Array.isArray(wrapped)
        ? wrapped
        : [{ ...rest, ...(credentialProvider ? { provider: credentialProvider } : {}) }]
      payload = {
        format: 'kiro-oauth-v1',
        provider: 'kiro',
        region: detectedRegion || (activeOption.provider === 'kiro' ? activeOption.region : 'us-east-1'),
        name: name.trim() || nickname || email || undefined,
        enabled: true,
        accounts,
        max_inflight: options.max_inflight,
        priority: options.priority,
      }
    } else if (provider === 'workbuddy') {
      // Shared normalize keeps hub workbuddy-accounts packs intact (same as batch import).
      payload = normalizeWorkbuddyImportBundle(bundle, {
        region: activeOption.region === 'global' ? 'global' : 'cn',
        name: name.trim() || undefined,
        enabled: true,
        max_inflight: options.max_inflight,
        priority: options.priority,
      })
    } else {
      if (!bundle.format) {
        const id = provider
        if (id === 'trae') bundle.format = 'trae-oauth-v1'
        else if (id === 'devin') bundle.format = 'devin-session-v1'
        else if (id === 'command') bundle.format = 'command-key-v1'
        else if (id === 'opencode') bundle.format = 'opencode-key-v1'
        else if (id === 'qwenwork') bundle.format = 'qwenwork-oauth-v1'
        else if (id === 'kimi') bundle.format = 'kimi-oauth-v1'
        else if (id === 'codearts') bundle.format = 'codearts-oauth-v1'
        else if (id === 'deveco') bundle.format = 'deveco-oauth-v1'
        else if (id === 'codex') bundle.format = 'codex-oauth-v1'
        else if (id === 'meta') bundle.format = 'meta-oauth-v1'
        else bundle.format = 'qoder-native-v1'
      }
      payload = {
        ...bundle,
        name: name.trim() || bundle.name,
        enabled: true,
        provider,
        region: detected.region || activeOption.region,
        max_inflight: options.max_inflight,
        priority: options.priority,
      }
    }
    try {
      setPhase('busy')
      const result = await importAccount(payload) as WorkbuddyImportResult
      const { failed, message } = summarizeWorkbuddyImportResult(result, t)
      setPhase('done')
      setMessage(message)
      onAdded()
      window.setTimeout(finishAndClose, failed > 0 ? 1600 : 700)
    } catch (error) {
      setPhase('idle')
      setMessage(error instanceof Error ? error.message : String(error))
    }
  }

  function onPickFile() {
    fileInput.current?.click()
  }

  function onFileChange(event: React.ChangeEvent<HTMLInputElement>) {
    const file = event.target.files?.[0]
    if (!file) return
    const reader = new FileReader()
    reader.onload = () => setJson(String(reader.result || ''))
    reader.readAsText(file)
    event.target.value = ''
  }

  const tabPending = (key: TabKey) => busy && tab === key
  const isZhipu = activeOption?.provider === 'zhipu'
  const isDoubao = activeOption?.provider === 'doubaowork'
  const isCustom = activeOption?.provider === 'custom'
  const methodOptions = [
    activeOption?.descriptor.capabilities?.browser_login !== false
      ? { value: 'browser' as const, label: t('tabBrowser') }
      : null,
    showPatTab ? { value: 'pat' as const, label: t('tabPat') } : null,
    showImportTab ? { value: 'import' as const, label: t('tabImport') } : null,
  ].filter(Boolean) as Array<{ value: TabKey; label: string }>

  const tabLead = tab === 'browser'
    ? t(activeOption?.provider === 'codex' ? 'wizardCodexBrowserLead' : 'wizardBrowserLead')
    : tab === 'pat'
      ? t(activeOption?.provider === 'command'
          ? 'wizardPatLeadCommand'
          : activeOption?.provider === 'opencode'
            ? 'wizardPatLeadOpenCode'
          : activeOption?.region === 'cn' && activeOption?.provider === 'qoder'
            ? 'wizardPatLeadCN'
            : 'wizardPatLead')
      : t('wizardImportLead')

  return (
    <Modal.Root isOpen={isOpen} onOpenChange={(next: boolean) => { if (!next) close() }}>
      <Modal.Backdrop variant="blur" isDismissable={!busy}>
        <Modal.Container
          size="lg"
          scroll="inside"
        >
          <Modal.Dialog className="w-full sm:w-[36rem] sm:max-w-[calc(100vw-2rem)] sm:min-h-[36rem]">
            <Modal.Header className="relative items-center justify-center px-12 pt-5 text-center">
              <div className="min-w-0">
                <Modal.Heading className="text-section font-semibold">{t('addAccountTitle')}</Modal.Heading>
                <p ref={stepDesc} className="mt-1 text-caption font-normal leading-5 text-muted">
                  {step === 'method' ? t('addAccountDesc') : (hint || t('addAccountDesc'))}
                </p>
              </div>
              <Modal.CloseTrigger aria-label={t('close')} className="absolute right-4 top-4 grid size-8 shrink-0 place-items-center rounded-lg text-muted transition-colors hover:bg-surface-secondary hover:text-foreground"><X size={16} /></Modal.CloseTrigger>
            </Modal.Header>
            <Modal.Body className={step === 'method' ? 'px-8 pb-5 sm:px-10' : 'px-6 pb-2'}>
              <div ref={stepBody}>
              {step === 'method' ? (
                <>
                  <section className="space-y-2.5">
                    {typesLoading ? (
                      <ProviderTileWallSkeleton ariaLabel={t('accountType')} />
                    ) : !typesReady ? (
                      <p className="rounded-lg bg-surface-secondary/45 px-3.5 py-3 text-caption leading-5 text-muted">{t('accountTypeHint')}</p>
                    ) : (
                      <ProviderTileWall
                        ariaLabel={t('accountType')}
                        options={providerOptions.map((option) => {
                          const regionLabel = option.descriptor.regions.find((r) => r.id === option.region)?.label
                            || regionLabels[option.region]
                            || ''
                          return {
                            id: option.id,
                            provider: option.provider,
                            label: optionLabel(option, t),
                            subtitle: regionLabel,
                            hint: optionHint(option, t),
                          }
                        })}
                        onSelect={chooseProvider}
                        disabled={settingsLocked}
                      />
                    )}
                  </section>
                  <div className="mt-4 text-center">
                    <CaiaiSoftLink className="text-xs" />
                  </div>
                </>
              ) : (
                <>
                  <div className="card flex flex-row items-center gap-3 rounded-xl bg-surface px-3 py-2.5">
                    <span className="shrink-0"><ProviderMark provider={activeOption?.provider} size={18} /></span>
                    <div className="min-w-0 flex-1">
                      <div className="truncate text-body font-medium text-foreground">{activeOption ? optionLabel(activeOption, t) : t('accountType')}</div>
                      <div className="truncate text-caption text-muted">{hint}</div>
                    </div>
                    <Button size="sm" variant="ghost" onPress={() => setStep('method')} isDisabled={busy || Boolean(createdId.current)}>
                      <CaretLeft size={12} />{t('wizardBack')}
                    </Button>
                  </div>
                  <div className="mt-4 space-y-3">
                    <div className="flex flex-col gap-1.5">
                      <Label className="text-body font-medium text-muted">{t('accountName')}</Label>
                      <Input
                        fullWidth
                        value={name}
                        onChange={(event) => setName(event.target.value)}
                        aria-label={t('accountName')}
                        disabled={settingsLocked}
                        autoFocus
                      />
                    </div>
                    <button
                      type="button"
                      onClick={() => setAdvancedOpen((open) => !open)}
                      aria-expanded={advancedOpen}
                      className="inline-flex items-center gap-1 text-caption font-medium text-muted transition-colors hover:text-foreground"
                    >
                      <CaretRight size={12} className={`transition-transform duration-200 ${advancedOpen ? 'rotate-90' : ''}`} />
                      {t('wizardAdvanced')}
                    </button>
                    {advancedOpen ? (
                      <div className="card gap-3 rounded-xl bg-surface px-3.5 py-3.5">
                        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                          <div className="space-y-1.5">
                            <Label className="text-body font-medium text-muted">{t('maxInflight')}</Label>
                            <NumberField
                              value={maxInFlight}
                              onChange={(value) => setMaxInFlight(value ?? 4)}
                              minValue={1}
                              maxValue={32}
                              isDisabled={settingsLocked}
                              isRequired
                            >
                              <NumberField.Group className="w-full">
                                <NumberField.DecrementButton />
                                <NumberField.Input aria-label={t('maxInflight')} />
                                <NumberField.IncrementButton />
                              </NumberField.Group>
                            </NumberField>
                            <Description className="text-caption leading-5 text-muted">{t('maxInflightHint')}</Description>
                          </div>
                          <div className="space-y-1.5">
                            <Label className="text-body font-medium text-muted">{t('priority')}</Label>
                            <NumberField
                              value={priority}
                              onChange={(value) => setPriority(value ?? 50)}
                              minValue={1}
                              maxValue={100}
                              isDisabled={settingsLocked}
                              isRequired
                            >
                              <NumberField.Group className="w-full">
                                <NumberField.DecrementButton />
                                <NumberField.Input aria-label={t('priority')} />
                                <NumberField.IncrementButton />
                              </NumberField.Group>
                            </NumberField>
                            <Description className="text-caption leading-5 text-muted">{t('priorityHint')}</Description>
                          </div>
                        </div>
                        <div className="space-y-1.5">
                          <Label className="text-body font-medium text-muted">{t('proxyUrl')}</Label>
                          <Input
                            value={proxyUrl}
                            onChange={(event) => setProxyUrl(event.target.value)}
                            placeholder={t('proxyUrlPlaceholder')}
                            aria-label={t('proxyUrl')}
                            disabled={settingsLocked}
                          />
                          <Description className="text-caption leading-5 text-muted">{t('accountProxyUrlHint')}</Description>
                        </div>
                        <AvailabilityScheduleFields
                          value={schedule}
                          onChange={setSchedule}
                          t={t}
                          disabled={settingsLocked}
                          compact
                        />
                      </div>
                    ) : null}
                  </div>

                  {isZhipu ? (
                    <div className="mt-4 flex flex-col gap-4">
                      <div className="space-y-2">
                        <span className="text-body font-medium text-muted">{t('zhipuAccountMode')}</span>
                        <OptionTiles
                          ariaLabel={t('zhipuAccountMode')}
                          columns={2}
                          value={zhipuMode}
                          onChange={(next) => { if (!busy) setZhipuMode(next) }}
                          options={[
                            { value: 'payg', label: t('zhipuModePayg'), hint: t('zhipuModePaygHint'), disabled: busy },
                            { value: 'coding', label: t('zhipuModeCoding'), hint: t('zhipuModeCodingHint'), disabled: busy },
                          ]}
                        />
                      </div>
                      <FormRow label={t('zhipuApiKey')}>
                        <Input type="password" value={zhipuKey} onChange={(event) => setZhipuKey(event.target.value)} placeholder={t('zhipuApiKeyPh')} aria-label={t('zhipuApiKey')} disabled={busy} />
                      </FormRow>
                      {zhipuMode === 'coding' ? (
                        <>
                          <FormRow label={t('zhipuOrganization')}>
                            <Input value={zhipuOrganization} onChange={(event) => setZhipuOrganization(event.target.value)} placeholder={t('zhipuOrganizationPh')} aria-label={t('zhipuOrganization')} disabled={busy} />
                          </FormRow>
                          <FormRow label={t('zhipuProject')}>
                            <Input value={zhipuProject} onChange={(event) => setZhipuProject(event.target.value)} placeholder={t('zhipuProjectPh')} aria-label={t('zhipuProject')} disabled={busy} />
                          </FormRow>
                        </>
                      ) : null}
                      {message ? (
                        <p className="flex items-center gap-2 rounded-lg bg-surface-secondary px-3 py-2 text-caption">{isDone ? <CheckCircle size={14} className="shrink-0 text-success" /> : null}<span className={isDone ? 'font-medium text-foreground' : 'text-muted'}>{message}</span></p>
                      ) : null}
                    </div>
                  ) : null}

                  {isDoubao ? (
                    <div className="mt-4 flex flex-col gap-4">
                      <p className="rounded-lg bg-surface-secondary/45 px-3.5 py-3 text-caption leading-5 text-muted">{t('doubaoCookieLead')}</p>
                      <FormRow label={t('doubaoCookieLabel')}>
                        <TextArea className="min-h-28 font-mono text-caption leading-5" value={doubaoCookies} onChange={(event) => setDoubaoCookies(event.target.value)} placeholder={t('doubaoCookiePh')} aria-label={t('doubaoCookieLabel')} disabled={busy} />
                      </FormRow>
                      {message ? (
                        <p className="flex items-center gap-2 rounded-lg bg-surface-secondary px-3 py-2 text-caption">{isDone ? <CheckCircle size={14} className="shrink-0 text-success" /> : null}<span className={isDone ? 'font-medium text-foreground' : 'text-muted'}>{message}</span></p>
                      ) : null}
                    </div>
                  ) : null}

                  {isCustom ? (
                    <div className="mt-4 flex flex-col gap-4">
                      <p className="rounded-lg bg-surface-secondary/45 px-3.5 py-3 text-caption leading-5 text-muted">{t('customEndpointLead')}</p>
                      <FormRow label={t('customBaseURL')}>
                        <Input value={customBaseURL} onChange={(event) => setCustomBaseURL(event.target.value)} placeholder={t('customBaseURLPh')} aria-label={t('customBaseURL')} disabled={busy} autoFocus />
                      </FormRow>
                      <FormRow label={t('customAPIKey')}>
                        <Input type="password" value={customKey} onChange={(event) => setCustomKey(event.target.value)} placeholder={t('customAPIKeyPh')} aria-label={t('customAPIKey')} disabled={busy} />
                      </FormRow>
                      <div className="space-y-2">
                        <span className="text-body font-medium text-muted">{t('customProtocol')}</span>
                        <OptionTiles
                          ariaLabel={t('customProtocol')}
                          columns={3}
                          value={customProtocol}
                          onChange={(next) => { if (!busy) setCustomProtocol(next) }}
                          options={[
                            { value: 'openai', label: t('customProtocolOpenAI'), hint: t('customProtocolOpenAIHint'), disabled: busy },
                            { value: 'anthropic', label: t('customProtocolAnthropic'), hint: t('customProtocolAnthropicHint'), disabled: busy },
                            { value: 'responses', label: t('customProtocolResponses'), hint: t('customProtocolResponsesHint'), disabled: busy },
                          ]}
                        />
                      </div>
                      <FormRow label={t('customModels')}>
                        <TextArea className="min-h-20 font-mono text-caption leading-5" value={customModels} onChange={(event) => setCustomModels(event.target.value)} placeholder={t('customModelsPh')} aria-label={t('customModels')} disabled={busy} />
                      </FormRow>
                      <p className="-mt-2 text-caption leading-5 text-muted">{t('customModelsHint')}</p>
                      <div className="space-y-2">
                        <span className="text-body font-medium text-muted">{t('customUsage')}</span>
                        <UsageQueryFields draft={customUsage} onChange={setCustomUsage} t={t} disabled={busy} />
                      </div>
                      {message ? (
                        <p className="flex items-center gap-2 rounded-lg bg-surface-secondary px-3 py-2 text-caption">{isDone ? <CheckCircle size={14} className="shrink-0 text-success" /> : null}<span className={isDone ? 'font-medium text-foreground' : 'text-muted'}>{message}</span></p>
                      ) : null}
                    </div>
                  ) : null}

                  {isZhipu || isDoubao || isCustom ? null : (
                    <>
                  <FilterToggle
                    className="mt-3"
                    value={tab}
                    onChange={(next) => {
                      if (!busy && next !== tab) {
                        setTab(next as TabKey)
                        setMessage('')
                        setAuthUrl('')
                        setAuthCopied(false)
                      }
                    }}
                    ariaLabel={t('authentication')}
                    options={methodOptions.map((option) => ({
                      id: option.value,
                      label: option.label,
                    }))}
                  />

                  <p className="mt-2 min-h-5 text-caption leading-5 text-muted">{tabLead}</p>

                  <div className="mt-3 flex flex-col gap-4">
                    {tab === 'browser' ? (
                      <>
                        {activeOption?.provider === 'codex' ? (
                          <OptionTiles
                            ariaLabel={t('codexLoginMethod')}
                            columns={2}
                            value={codexLoginMethod}
                            onChange={(next) => { if (!busy) setCodexLoginMethod(next) }}
                            options={[
                              { value: 'cli', label: t('codexLoginCli'), hint: t('codexLoginCliHint'), disabled: busy || Boolean(createdId.current) },
                              { value: 'chatgpt', label: t('codexLoginChatGPT'), hint: t('codexLoginChatGPTHint'), disabled: busy || Boolean(createdId.current) },
                            ]}
                          />
                        ) : null}
                        {activeOption?.provider === 'kiro' ? (
                          <>
                            <OptionTiles
                              ariaLabel={t('kiroLoginMethod')}
                              columns={2}
                              value={kiroLoginMethod}
                              onChange={(next) => { if (!busy) setKiroLoginMethod(next) }}
                              options={[
                                { value: 'builder_id', label: t('kiroLoginBuilder'), hint: t('kiroLoginBuilderHint'), disabled: busy || Boolean(createdId.current) },
                                { value: 'idc', label: t('kiroLoginIDC'), hint: t('kiroLoginIDCHint'), disabled: busy || Boolean(createdId.current) },
                                { value: 'sso', label: t('kiroLoginSSO'), hint: t('kiroLoginSSOHint'), disabled: busy || Boolean(createdId.current) },
                                { value: 'microsoft', label: t('kiroLoginMicrosoft'), hint: t('kiroLoginMicrosoftHint'), disabled: busy || Boolean(createdId.current) },
                              ]}
                            />
                            {kiroLoginMethod === 'idc' ? (
                              <FormRow label={t('kiroIDCStartURL')}>
                                <Input value={kiroStartURL} onChange={(event) => setKiroStartURL(event.target.value)} placeholder={t('kiroIDCStartURLPh')} aria-label={t('kiroIDCStartURL')} disabled={busy} />
                              </FormRow>
                            ) : null}
                          </>
                        ) : null}
                        {authUrl ? (
                          <div className="card rounded-xl bg-surface px-3 py-2.5">
                            <div className="flex items-center gap-2 text-caption">
                              <StatusIcon phase={phase} busy={busy} tab={tab} forTab="browser" />
                              <span className="text-muted">{message || t('loginOpenMsg')}</span>
                            </div>
                            <code className="mono mt-2 block break-all text-caption leading-5 text-foreground">{authUrl}</code>
                            <div className="mt-2 flex flex-wrap gap-2">
                              <Button size="sm" variant="secondary" onPress={() => window.open(authUrl, '_blank', 'noopener,noreferrer')}>
                                <ArrowSquareOut size={14} />{t('openAuthUrl')}
                              </Button>
                              <Button
                                size="sm"
                                variant="ghost"
                                onPress={() => {
                                  void copyText(authUrl).then((ok) => {
                                    if (!ok) return
                                    setAuthCopied(true)
                                    window.setTimeout(() => setAuthCopied(false), 1100)
                                  })
                                }}
                              >
                                <CopyIcon copied={authCopied} />
                                {authCopied ? t('copied') : t('copy')}
                              </Button>
                            </div>
                          </div>
                        ) : null}
                        {message && !authUrl ? (
                          <p className="flex items-center gap-2 rounded-lg bg-surface-secondary px-3 py-2 text-caption">{isDone ? <CheckCircle size={14} className="shrink-0 text-success" /> : null}<span className={isDone ? 'font-medium text-foreground' : 'text-muted'}>{message}</span></p>
                        ) : null}
                        {showCallbackPaste ? (
                          <div className="space-y-2">
                            <div className="space-y-1 text-caption leading-4 text-muted">
                              <p>{t(callbackLeadKey)}</p>
                              {activeOption?.provider === 'deveco' ? (
                                // 这一步是操作者真正要做的动作，加粗成正文色，避免和
                                // 上面的原因说明一起被当成可忽略的灰字。
                                <p className="font-semibold text-foreground">{t('devecoCallbackSteps')}</p>
                              ) : null}
                            </div>
                            <TextArea
                              className="h-28 w-full resize-none font-mono text-caption leading-5"
                              value={callbackUrl}
                              onChange={(event) => setCallbackUrl(event.target.value)}
                              placeholder={t(callbackPhKey)}
                              aria-label={t(callbackPhKey)}
                              disabled={isDone}
                            />
                            <Button size="sm" variant="secondary" isPending={phase === 'busy' && Boolean(callbackUrl.trim())} onPress={() => void runCallback()} isDisabled={isDone}>
                              {t('wizardSubmitCallback')}
                            </Button>
                          </div>
                        ) : null}
                      </>
                    ) : tab === 'pat' ? (
                      <>
                        <FormRow label={t('tabPat')}>
                          <Input type="password" value={pat} onChange={(event) => setPat(event.target.value)} placeholder={t('wizardPatPh')} aria-label={t('wizardPatPh')} disabled={busy} />
                        </FormRow>
                        {message ? (
                          <p className="flex items-center gap-2 rounded-lg bg-surface-secondary px-3 py-2 text-caption">{isDone ? <CheckCircle size={14} className="shrink-0 text-success" /> : null}<span className={isDone ? 'font-medium text-foreground' : 'text-muted'}>{message}</span></p>
                        ) : null}
                      </>
                    ) : (
                      <>
                        <div className="flex items-center justify-between gap-3">
                          <span className="text-caption font-medium text-muted">JSON</span>
                          <Button size="sm" variant="secondary" onPress={onPickFile} isDisabled={busy}><FileCode size={13} />{t('wizardChooseFile')}</Button>
                          <input ref={fileInput} type="file" accept="application/json,.json" className="hidden" onChange={onFileChange} />
                        </div>
                        <TextArea className="min-h-32 font-mono text-caption" value={json} onChange={(event) => setJson(event.target.value)} placeholder={t('wizardImportPh')} aria-label={t('tabImport')} disabled={busy} />
                        {message ? (
                          <p className="flex items-center gap-2 rounded-lg bg-surface-secondary px-3 py-2 text-caption">{isDone ? <CheckCircle size={14} className="shrink-0 text-success" /> : null}<span className={isDone ? 'font-medium text-foreground' : 'text-muted'}>{message}</span></p>
                        ) : null}
                      </>
                    )}
                  </div>
                    </>
                  )}
                </>
              )}
              </div>
            </Modal.Body>
            <Modal.Footer className="justify-end gap-2 px-5 pb-5">
              <Button variant="ghost" onPress={close} isDisabled={busy}>{t('cancel')}</Button>
              {step === 'login' && isZhipu ? (
                <Button isPending={phase === 'busy'} onPress={() => void runZhipu()} isDisabled={isDone}>
                  {isDone ? <><CheckCircle size={15} />{t('wizardAccountReady')}</> : <><Key size={15} />{t('zhipuCreate')}</>}
                </Button>
              ) : null}
              {step === 'login' && isDoubao ? (
                <Button isPending={phase === 'busy'} onPress={() => void runDoubao()} isDisabled={isDone}>
                  {isDone ? <><CheckCircle size={15} />{t('wizardAccountReady')}</> : <><Key size={15} />{t('doubaoImport')}</>}
                </Button>
              ) : null}
              {step === 'login' && isCustom ? (
                <Button isPending={phase === 'busy'} onPress={() => void runCustom()} isDisabled={isDone}>
                  {isDone ? <><CheckCircle size={15} />{t('wizardAccountReady')}</> : <><Key size={15} />{t('customCreate')}</>}
                </Button>
              ) : null}
              {step === 'login' && !isZhipu && !isDoubao && !isCustom && tab === 'browser' ? (
                <Button isPending={tabPending('browser')} onPress={() => void runBrowser()} isDisabled={isDone}>
                  {isDone ? <><CheckCircle size={15} />{t('wizardAccountReady')}</> : <><ShieldCheck size={15} />{t('wizardStartBrowser')}</>}
                </Button>
              ) : null}
              {step === 'login' && !isZhipu && !isDoubao && !isCustom && tab === 'pat' ? (
                <Button isPending={tabPending('pat')} onPress={() => void runPat()} isDisabled={isDone}>
                  {isDone ? <><CheckCircle size={15} />{t('patDone')}</> : <><Key size={15} />{t('wizardCreateAndLogin')}</>}
                </Button>
              ) : null}
              {step === 'login' && !isZhipu && !isDoubao && !isCustom && tab === 'import' ? (
                <Button isPending={tabPending('import')} onPress={() => void runImport()} isDisabled={isDone}>
                  {isDone ? <><CheckCircle size={15} />{t('accountImported')}</> : <><FileCode size={15} />{t('importCredential')}</>}
                </Button>
              ) : null}
            </Modal.Footer>
          </Modal.Dialog>
        </Modal.Container>
      </Modal.Backdrop>
    </Modal.Root>
  )
}
