export type MarkdownLink =
  { kind: 'anchor'; fragment: string } |
  { kind: 'project'; path: string; fragment: string } |
  { kind: 'external'; href: string } |
  { kind: 'invalid' }

export function projectMarkdownLink(file: string, href: string): MarkdownLink {
  const raw = href.trim()
  if (/^(?:https?:\/\/|\/\/)/i.test(raw)) {
    try {
      const target = new URL(raw, location.origin)
      if (target.protocol === 'https:' || target.protocol === 'http:') return { kind: 'external', href: target.href }
    } catch { /* Invalid URL. */ }
    return { kind: 'invalid' }
  }
  if (/^[a-z][a-z0-9+.-]*:/i.test(raw) || raw.startsWith('/')) return { kind: 'invalid' }
  const i = raw.indexOf('#')
  try {
    const fragment = i >= 0 ? decodeURIComponent(raw.slice(i + 1)) : ''
    const path = decodeURIComponent((i >= 0 ? raw.slice(0, i) : raw).split('?')[0]!)
    if (path.includes('\\') || path.includes('\0') || path.startsWith('/')) return { kind: 'invalid' }
    if (!path) return { kind: 'anchor', fragment }
    const segments = file.split('/').slice(0, -1)
    for (const segment of path.split('/')) {
      if (!segment || segment === '.') continue
      if (segment === '..') {
        if (segments.length === 0) return { kind: 'invalid' }
        segments.pop()
      } else segments.push(segment)
    }
    return { kind: 'project', path: segments.join('/'), fragment }
  } catch {
    return { kind: 'invalid' }
  }
}

export function markdownSlug(text: string) {
  return text.trim().toLowerCase().replace(/[^\p{L}\p{N}_\s-]/gu, '').replace(/\s+/g, '-')
}
