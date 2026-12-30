// Adapted from shadcnuikit/components/ui/bubble.tsx: secondary and ghost messages.
import type * as React from 'react'
import { cn } from '@heroui/react'

export function Bubble({
  variant = 'secondary',
  align = 'start',
  className,
  ...props
}: React.ComponentProps<'div'> &
  {
    variant?: 'secondary' | 'ghost'
    align?: 'start' | 'end'
  }) {
  return (
    <div
      data-slot='bubble'
      data-variant={variant}
      data-align={align}
      className={cn(
        'group/bubble relative flex min-w-0 flex-col gap-1 data-[align=end]:self-end',
        variant === 'secondary' ? 'ml-auto w-fit max-w-[92%] sm:max-w-[78%]' : 'max-w-[96%] sm:max-w-[88%]',
        className,
      )}
      {...props}
    />
  )
}

export function BubbleContent({
  className,
  ...props
}: React.ComponentProps<'div'>) {
  return (
    <div
      data-slot='bubble-content'
      className={cn(
        'max-w-full min-w-0 wrap-break-word text-body leading-relaxed',
        'group-data-[variant=secondary]/bubble:rounded-xl group-data-[variant=secondary]/bubble:bg-surface-secondary group-data-[variant=secondary]/bubble:px-3.5 group-data-[variant=secondary]/bubble:py-2.5',
        'group-data-[variant=ghost]/bubble:px-0.5',
        className,
      )}
      {...props}
    />
  )
}
