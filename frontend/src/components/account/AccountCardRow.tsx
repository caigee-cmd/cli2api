/**
 * Memoized thin wrapper around AccountCard.
 *
 * AccountsPage creates one of these per visible row. The wrapper accepts a
 * single stable `onAction` dispatch instead of per-event inline closures, so
 * React.memo can skip re-renders for cards whose props have not changed.
 *
 * Layout and business logic remain in AccountCard; this file only owns the
 * memo boundary and the per-account closure construction.
 */
import { memo } from 'react'
import { AccountCard, type AccountBusyKind, type CheckinFeedback } from './AccountCard'
import type { AccountRow } from '@/lib/account'
import type { ModelCoverageAccount } from '@/api/types'

type Translate = (key: string, vars?: Record<string, string | number>) => string

// ---------------------------------------------------------------------------
// Action union — dispatched from card event handlers to the page.
// ---------------------------------------------------------------------------
export type CardAction =
  | { kind: 'patChange'; id: string; value: string }
  | { kind: 'callbackChange'; id: string; value: string }
  | { kind: 'submitCallback'; id: string }
  | { kind: 'deviceLogin'; id: string; loginMethod?: string }
  | { kind: 'patLogin'; id: string }
  | { kind: 'export'; id: string }
  | { kind: 'refresh'; id: string }
  | { kind: 'delete'; id: string }
  | { kind: 'toggle'; id: string; selected: boolean }
  | { kind: 'toggleAutoCheckin'; id: string; selected: boolean }
  | { kind: 'checkin'; id: string }
  | { kind: 'claimStudentCredit'; id: string }
  | { kind: 'viewCheckins'; id: string }
  | { kind: 'edit'; id: string }
  | { kind: 'toggleAuthPanel'; id: string }
  | { kind: 'viewModels'; id: string }
  | { kind: 'clearCooldown'; id: string; model?: string }
  | { kind: 'pullOverage'; id: string }
  | { kind: 'toggleOverage'; id: string; enabled: boolean }

// ---------------------------------------------------------------------------
// Props — all primitives + stable onAction; no inline closures from parent.
// ---------------------------------------------------------------------------
export type AccountCardRowProps = {
  account: AccountRow
  coverage?: ModelCoverageAccount
  busyKind: AccountBusyKind | ''
  authPanelOpen: boolean
  authUrl: string
  note: string
  pat: string
  callbackUrl: string
  t: Translate
  browserLogin: boolean
  patLogin: boolean
  checkinDefaultTime?: string
  checkinTimezone?: string
  checkinFeedback: CheckinFeedback | null
  overageWritable: boolean
  /** Whether onCheckin / onToggleAutoCheckin / onViewCheckins should be active. */
  canCheckin: boolean
  /** Whether onClaimStudentCredit should be active. */
  canClaimStudentCredit: boolean
  /** Whether onPullOverage / onToggleOverage should be active. */
  canKiroOverage: boolean
  /** Single stable dispatch — the page wires this via useCallback + ref. */
  onAction: (action: CardAction) => void
}

function AccountCardRowImpl({
  account,
  coverage,
  busyKind,
  authPanelOpen,
  authUrl,
  note,
  pat,
  callbackUrl,
  t,
  browserLogin,
  patLogin,
  checkinDefaultTime,
  checkinTimezone,
  checkinFeedback,
  overageWritable,
  canCheckin,
  canClaimStudentCredit,
  canKiroOverage,
  onAction,
}: AccountCardRowProps) {
  const id = account.id
  return (
    <AccountCard
      account={account}
      coverage={coverage}
      busyKind={busyKind}
      authPanelOpen={authPanelOpen}
      authUrl={authUrl || undefined}
      note={note || undefined}
      pat={pat}
      t={t}
      browserLogin={browserLogin}
      patLogin={patLogin}
      onPatChange={(value) => onAction({ kind: 'patChange', id, value })}
      onDeviceLogin={(loginMethod) => onAction({ kind: 'deviceLogin', id, loginMethod })}
      onPatLogin={() => onAction({ kind: 'patLogin', id })}
      callbackUrl={callbackUrl || undefined}
      onCallbackChange={(value) => onAction({ kind: 'callbackChange', id, value })}
      onSubmitCallback={() => onAction({ kind: 'submitCallback', id })}
      onExport={() => onAction({ kind: 'export', id })}
      onRefresh={() => onAction({ kind: 'refresh', id })}
      onDelete={() => onAction({ kind: 'delete', id })}
      onToggle={(selected) => onAction({ kind: 'toggle', id, selected })}
      checkinDefaultTime={checkinDefaultTime}
      checkinTimezone={checkinTimezone}
      onToggleAutoCheckin={canCheckin ? (selected) => onAction({ kind: 'toggleAutoCheckin', id, selected }) : undefined}
      onCheckin={canCheckin ? () => onAction({ kind: 'checkin', id }) : undefined}
      onClaimStudentCredit={canClaimStudentCredit ? () => onAction({ kind: 'claimStudentCredit', id }) : undefined}
      checkinFeedback={checkinFeedback}
      onViewCheckins={canCheckin ? () => onAction({ kind: 'viewCheckins', id }) : undefined}
      onEdit={() => onAction({ kind: 'edit', id })}
      onToggleAuthPanel={() => onAction({ kind: 'toggleAuthPanel', id })}
      onViewModels={() => onAction({ kind: 'viewModels', id })}
      onClearCooldown={(model) => onAction({ kind: 'clearCooldown', id, model })}
      onPullOverage={canKiroOverage ? () => onAction({ kind: 'pullOverage', id }) : undefined}
      onToggleOverage={canKiroOverage ? (enabled) => onAction({ kind: 'toggleOverage', id, enabled }) : undefined}
      overageWritable={overageWritable}
    />
  )
}

/**
 * Memoized card row. React skips the render entirely when no prop changes.
 * Key invariants for the skip to fire:
 * - `account` keeps the same object identity when the API data has not changed
 *   (AccountsPage's displayRows preserves identity for unmodified rows).
 * - `onAction` is stable across page renders (useCallback + ref in AccountsPage).
 * - All other props are primitives or stable-identity objects.
 */
export const AccountCardRow = memo(AccountCardRowImpl)
