import freemilkMark from '@/assets/freemilk-mark.png'

type Props = {
  size?: number
  className?: string
}

// FreeMilk brand mark, taken from the Mac app icon.
export function FreeMilkMark({ size = 16, className = '' }: Props) {
  return (
    <img
      src={freemilkMark}
      alt=""
      width={size}
      height={size}
      className={`block shrink-0 rounded-[22%] ${className}`.trim()}
      draggable={false}
    />
  )
}
