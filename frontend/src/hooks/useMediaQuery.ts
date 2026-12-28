import { useEffect, useState } from 'react'

/**
 * Subscribes to a CSS media query. Used where rendering both breakpoint
 * variants would double the work (for example a 500-row table plus its mobile
 * card list); CSS-only hiding keeps both trees mounted and both re-render on
 * every hover.
 */
export function useMediaQuery(query: string): boolean {
  const [matches, setMatches] = useState(() =>
    typeof window === 'undefined' ? false : window.matchMedia(query).matches,
  )
  useEffect(() => {
    if (typeof window === 'undefined') return
    const mql = window.matchMedia(query)
    const onChange = (event: MediaQueryListEvent) => setMatches(event.matches)
    setMatches(mql.matches)
    mql.addEventListener('change', onChange)
    return () => mql.removeEventListener('change', onChange)
  }, [query])
  return matches
}
