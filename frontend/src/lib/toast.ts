import { Toast } from '@heroui/react'

export type ToastType = 'loading' | 'success' | 'error' | 'info'

export type ToastInput = {
  id?: string
  type?: ToastType
  title: string
  description?: string
  /** Milliseconds before it closes; loading toasts wait for an update. */
  duration?: number
}

const variants = { loading: 'default', success: 'success', error: 'danger', info: 'accent' } as const
const durations = { loading: 0, success: 3200, error: 6000, info: 4000 }

// Progress and the final result share one logical id. Apply queue changes
// synchronously so a fast result can close its pending toast immediately.
export const consoleToasts = new Toast.Queue({ maxVisibleToasts: 4, wrapUpdate: (update) => update() })
const keys = new Map<string, string>()

export function toast({ id, type = 'info', title, description, duration }: ToastInput) {
  const previous = id && keys.get(id)
  if (previous) consoleToasts.close(previous)
  const key = consoleToasts.add({ title, description, variant: variants[type], isLoading: type === 'loading' }, {
    timeout: duration ?? durations[type],
    onClose: () => {
      if (id && keys.get(id) === key) keys.delete(id)
    },
  })
  if (id) keys.set(id, key)
  return id ?? key
}
