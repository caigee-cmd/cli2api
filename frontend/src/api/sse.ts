export function splitFrames(buffer: string): { frames: string[]; rest: string } {
  const frames: string[] = []
  const normalized = buffer.replace(/\r\n/g, '\n')
  let start = 0
  let end = normalized.indexOf('\n\n')
  while (end !== -1) {
    frames.push(normalized.slice(start, end))
    start = end + 2
    end = normalized.indexOf('\n\n', start)
  }
  return { frames, rest: normalized.slice(start) }
}

export function parseFrame(frame: string): { id?: number; event?: string; data?: string } {
  const out: { id?: number; event?: string; data?: string } = {}
  const dataLines: string[] = []
  for (const line of frame.split('\n')) {
    if (!line || line.startsWith(':')) continue
    const colon = line.indexOf(':')
    const field = colon === -1 ? line : line.slice(0, colon)
    const rawValue = colon === -1 ? '' : line.slice(colon + 1)
    const value = rawValue.startsWith(' ') ? rawValue.slice(1) : rawValue
    if (field === 'id') {
      const id = Number(value)
      if (Number.isFinite(id)) out.id = id
    } else if (field === 'event') {
      out.event = value
    } else if (field === 'data') {
      dataLines.push(value)
    }
  }
  if (dataLines.length) out.data = dataLines.join('\n')
  return out
}
