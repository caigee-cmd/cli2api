// Horizontal slots from shadcnuikit/components/ui/attachment.tsx, using HeroUI tokens.
import type * as React from 'react'
import { cn } from '@heroui/react'

export function Attachment({
  className,
  size = 'sm',
  ...props
}: React.ComponentProps<'div'> &
  {
    size?: 'sm' | 'xs'
  }) {
  return (
    <div
      data-slot='attachment'
      data-size={size}
      className={cn(
        'group/attachment relative flex w-fit min-w-0 items-center rounded-xl bg-surface text-caption',
        size === 'sm' ? 'max-w-56 gap-2 p-1.5' : 'max-w-48 gap-1.5 px-1.5 py-1',
        className,
      )}
      {...props}
    />
  )
}

export function AttachmentMedia({
  className,
  variant = 'icon',
  ...props
}: React.ComponentProps<'div'> & { variant?: 'icon' | 'image' }) {
  return (
    <div
      data-slot='attachment-media'
      data-variant={variant}
      className={cn(
        'grid size-8 shrink-0 place-items-center overflow-hidden rounded-lg bg-surface-secondary text-muted group-data-[size=xs]/attachment:size-7',
        variant === 'image' && '[&_img]:size-full [&_img]:object-cover',
        className,
      )}
      {...props}
    />
  )
}

export function AttachmentContent({
  className,
  ...props
}: React.ComponentProps<'div'>) {
  return (
    <div
      data-slot='attachment-content'
      className={cn(
        'max-w-full min-w-0 flex-1 leading-tight',
        className
      )}
      {...props}
    />
  )
}

export function AttachmentTitle({
  className,
  ...props
}: React.ComponentProps<'span'>) {
  return (
    <span
      data-slot='attachment-title'
      className={cn(
        'block max-w-full min-w-0 truncate font-medium',
        className
      )}
      {...props}
    />
  )
}

export function AttachmentDescription({
  className,
  ...props
}: React.ComponentProps<'span'>) {
  return (
    <span
      data-slot='attachment-description'
      className={cn(
        'mt-0.5 block min-w-0 truncate mono text-caption text-muted',
        'max-w-full',
        className
      )}
      {...props}
    />
  )
}
