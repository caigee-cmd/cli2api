type Props = {
  size?: number
  className?: string
}

// Socket-and-plug mark for the custom endpoint tiles: one endpoint, any
// upstream. Decorative; the provider name sits next to it.
export function CustomMark({ size = 16, className = '' }: Props) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      className={`block shrink-0 text-foreground ${className}`.trim()}
      aria-hidden="true"
    >
      <g
        fill="none"
        stroke="currentColor"
        strokeWidth="1.8"
        strokeLinecap="round"
        strokeLinejoin="round"
      >
        <path d="M9 3.2v3.4M15 3.2v3.4M7.4 6.6h9.2a2.2 2.2 0 0 1 2.2 2.2v2.6a2.2 2.2 0 0 1-2.2 2.2H7.4a2.2 2.2 0 0 1-2.2-2.2V8.8a2.2 2.2 0 0 1 2.2-2.2Z" />
        <path d="M12 13.6v7.2" />
      </g>
    </svg>
  )
}
