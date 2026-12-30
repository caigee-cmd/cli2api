import type { ReactNode } from 'react'
import { Label, Radio, RadioGroup } from '@heroui/react'

type Option<T extends string> = {
  value: T
  label: string
  hint?: string
  icon?: ReactNode
  disabled?: boolean
}

type Props<T extends string> = {
  options: Array<Option<T>>
  value: T
  onChange: (value: T) => void
  ariaLabel: string
  columns?: 1 | 2 | 3
  className?: string
}

const columnClass = {
  1: 'grid-cols-1',
  2: 'grid-cols-1 sm:grid-cols-2',
  3: 'grid-cols-1 sm:grid-cols-3',
} as const

export function OptionTiles<T extends string>({
  options,
  value,
  onChange,
  ariaLabel,
  columns = 2,
  className = '',
}: Props<T>) {
  return (
    <RadioGroup
      aria-label={ariaLabel}
      value={value}
      onChange={(next) => onChange(next as T)}
      className={`grid gap-3 ${columnClass[columns]} ${className}`.trim()}
    >
      {options.map((option) => (
        <Radio key={option.value} value={option.value} isDisabled={option.disabled} className="mt-0 min-w-0">
          <Radio.Content className="w-full min-w-0 gap-2 rounded-xl bg-surface px-3 py-3 shadow-surface transition-colors hover:bg-surface-secondary data-selected:bg-accent-soft">
            <Radio.Control><Radio.Indicator /></Radio.Control>
            {option.icon}
            <Label className="min-w-0 flex-1 text-body leading-5">
              <span title={option.hint}>{option.label}</span>
            </Label>
          </Radio.Content>
        </Radio>
      ))}
    </RadioGroup>
  )
}
