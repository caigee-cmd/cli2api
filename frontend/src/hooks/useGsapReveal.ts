import { useLayoutEffect, type RefObject } from 'react'
import { prefersReducedMotion } from '@/lib/motionPreferences'

export function useGsapReveal(rootRef: RefObject<HTMLElement | null>, key: string) {
  useLayoutEffect(() => {
    const root = rootRef.current
    if (!root) return

    let active = true
    let generation = 0
    let revert: (() => void) | undefined
    const motionPreference = window.matchMedia('(prefers-reduced-motion: reduce)')

    const syncReveal = () => {
      generation++
      revert?.()
      revert = undefined
      if (motionPreference.matches) return

      const currentGeneration = generation
      void import('gsap').then(({ default: gsap }) => {
        if (!active || currentGeneration !== generation || !root.isConnected || motionPreference.matches) return
        const media = gsap.matchMedia(root)
        media.add('(prefers-reduced-motion: no-preference)', () => {
          const items = gsap.utils.toArray<HTMLElement>('[data-gsap-reveal]')
          if (!items.length) return
          gsap.from(items, {
            autoAlpha: 0,
            y: 10,
            duration: 0.42,
            ease: 'power3.out',
            stagger: 0.045,
            clearProps: 'all',
          })
        })
        revert = () => media.revert()
      }).catch(() => {})
    }

    motionPreference.addEventListener('change', syncReveal)
    syncReveal()

    return () => {
      active = false
      generation++
      motionPreference.removeEventListener('change', syncReveal)
      revert?.()
    }
  }, [rootRef, key])
}

export function pressScale(target: HTMLElement) {
  if (prefersReducedMotion()) return
  void import('gsap').then(({ default: gsap }) => {
    if (!target.isConnected || prefersReducedMotion()) return
    gsap.fromTo(target, { scale: 0.975 }, { scale: 1, duration: 0.18, ease: 'power2.out', overwrite: true })
  }).catch(() => {})
}
