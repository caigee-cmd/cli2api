type Props = {
  size?: number
  className?: string
}

// Geometric mark for the OpenCode tiles. Decorative; the provider name sits next to it.
export function OpenCodeMark({ size = 16, className = '' }: Props) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      className={`block shrink-0 text-foreground ${className}`.trim()}
      aria-hidden="true"
    >
      <path
        fill="none"
        stroke="currentColor"
        strokeWidth="1.8"
        strokeLinecap="round"
        strokeLinejoin="round"
        d="M8.2 7.4 4.4 12l3.8 4.6M15.8 7.4 19.6 12l-3.8 4.6M13.4 6.2l-2.8 11.6"
      />
    </svg>
  )
}
