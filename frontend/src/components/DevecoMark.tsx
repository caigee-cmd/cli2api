type Props = {
  size?: number
  className?: string
}

// Geometric mark for the DevEco Code tiles. Decorative; the provider name
// sits next to it.
export function DevecoMark({ size = 16, className = '' }: Props) {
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
        d="M4.5 6.5h8.2a5.5 5.5 0 0 1 0 11H4.5zM4.5 12h7.6"
      />
    </svg>
  )
}
