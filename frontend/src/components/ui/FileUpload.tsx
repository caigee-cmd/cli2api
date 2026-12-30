import { useId, type ReactNode } from 'react'
import { Input, Label, buttonVariants, cn } from '@heroui/react'

// File selection from shadcnuikit/file-upload, with HeroUI field and button styles.
// A direct label association keeps the picker usable on mobile Safari.
export function FileUpload({ id, label, icon, isIconOnly, isDisabled, accept = '.json,application/json,text/json', multiple, onFilesAdded }: {
  id?: string
  label: string
  icon: ReactNode
  isIconOnly?: boolean
  isDisabled?: boolean
  accept?: string
  multiple?: boolean
  onFilesAdded: (files: File[]) => void
}) {
  const inputId = useId()
  return (
    <span className="relative inline-flex rounded-lg focus-within:ring-2 focus-within:ring-focus">
      <Input
        id={id ?? inputId}
        className="sr-only"
        type="file"
        multiple={multiple}
        accept={accept}
        disabled={isDisabled}
        aria-label={label}
        onChange={(event) => {
          const files = Array.from(event.currentTarget.files ?? [])
          event.currentTarget.value = ''
          if (files.length) onFilesAdded(files)
        }}
      />
      <Label
        htmlFor={id ?? inputId}
        isDisabled={isDisabled}
        className={cn(buttonVariants({ size: 'sm', variant: isIconOnly ? 'ghost' : 'secondary', isIconOnly }), isDisabled && 'pointer-events-none opacity-50')}
      >
        {icon}
        {!isIconOnly && label}
      </Label>
    </span>
  )
}
