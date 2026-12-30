import { useEffect, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { duration } from '@/lib/motion'
import { prefersReducedMotion } from '@/lib/motionPreferences'

const SWAP_MS = duration.slow * 1000
const EASE = 'cubic-bezier(0.22, 1, 0.36, 1)'

function release(el: Element | null | undefined) {
  el?.getAnimations().forEach((animation) => animation.cancel())
}

/**
 * Swaps content when `id` changes. The outgoing frame is a frozen copy of
 * what was on screen: it blurs out while the new frame blurs in, and the box
 * height eases when the two differ. The same id updates in place.
 */
export function BlurCrossfade({
  id,
  children,
  className,
  busy = false,
}: {
  id: string | number
  children: ReactNode
  className?: string
  busy?: boolean
}) {
  const rootRef = useRef<HTMLDivElement>(null)
  const currentRef = useRef<HTMLDivElement>(null)
  const exitRef = useRef<HTMLDivElement>(null)
  const played = useRef(id)
  const ghost = useRef<HTMLElement | null>(null)
  const heightRef = useRef(0)
  const [exitHTML, setExitHTML] = useState<string | null>(null)

  useLayoutEffect(() => {
    const root = rootRef.current
    const layer = currentRef.current
    if (!root || !layer) return
    const nextH = layer.offsetHeight

    if (played.current !== id) {
      const shot = ghost.current
      played.current = id
      // A hidden document pauses the animation timeline. fill:'both' would
      // then hold the first keyframe, and the new frame stays invisible.
      const animate = Boolean(shot) && !prefersReducedMotion() && !document.hidden
      if (animate && shot) {
        setExitHTML(shot.innerHTML)
        release(layer)
        const incoming = layer.animate(
          [
            { opacity: 0, filter: 'blur(8px)', transform: 'scale(0.985)' },
            { opacity: 1, filter: 'blur(0px)', transform: 'none' },
          ],
          { duration: SWAP_MS, easing: EASE, fill: 'both' },
        )
        incoming.onfinish = () => incoming.cancel()
        const prevH = root.hasAttribute('data-busy') ? root.getBoundingClientRect().height : heightRef.current
        if (prevH > 0 && Math.abs(prevH - nextH) >= 1) {
          root.style.transition = 'none'
          root.style.height = `${prevH}px`
          void root.offsetHeight
          root.style.transition = `height ${SWAP_MS}ms ${EASE}`
          root.style.height = `${nextH}px`
        }
      } else if (root) {
        release(layer)
        root.style.height = ''
        root.style.transition = ''
        setExitHTML(null)
      }
    }

    heightRef.current = nextH
    ghost.current = layer.cloneNode(true) as HTMLElement
  }, [id, children])

  useLayoutEffect(() => {
    const host = exitRef.current
    if (!host || !exitHTML || prefersReducedMotion()) return
    host.getAnimations().forEach((animation) => animation.cancel())
    host.animate(
      [
        { opacity: 1, filter: 'blur(0px)', transform: 'none' },
        { opacity: 0, filter: 'blur(8px)', transform: 'scale(1.015)' },
      ],
      { duration: SWAP_MS * 0.8, easing: 'ease-in', fill: 'both' },
    )
  }, [exitHTML])

  useEffect(() => {
    if (!exitHTML) return
    const root = rootRef.current
    const timer = window.setTimeout(() => {
      release(currentRef.current)
      release(exitRef.current)
      if (root) {
        root.style.height = ''
        root.style.transition = ''
      }
      setExitHTML(null)
    }, SWAP_MS + 40)
    return () => window.clearTimeout(timer)
  }, [exitHTML])

  return (
    <div
      ref={rootRef}
      className={['blur-x', className].filter(Boolean).join(' ')}
      data-busy={exitHTML ? '' : undefined}
      aria-busy={busy || undefined}
    >
      <div ref={currentRef} className="blur-x__layer">
        {children}
      </div>
      {exitHTML ? (
        <div
          ref={exitRef}
          className="blur-x__layer blur-x__layer--out"
          aria-hidden="true"
          inert
          dangerouslySetInnerHTML={{ __html: exitHTML }}
        />
      ) : null}
    </div>
  )
}
