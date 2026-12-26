/**
 * What to look for, given what was typed. A pasted address counts as its hostname, so
 * "https://shop.example.com/cart" finds the app at shop.example.com.
 */
export function searchTerm(typed: string): string {
  const text = typed.trim().toLowerCase()
  const url = /^[a-z][a-z0-9+.-]*:\/\/([^/?#]*)/.exec(text)
  const host = url ? url[1].replace(/^.*@/, '') : text.replace(/^([^/\s]+\.[^/\s]+)\/.*$/, '$1')
  return host.replace(/^([^:]+\.[^:]+):\d*$/, '$1')
}

export type AppMatch = {
  /** The domain that matched, when nothing more obvious did. */
  domain?: string
  /** Lower comes first. */
  rank: number
}

/** Matches an app by name, project or domain; null when none does. `term` is a searchTerm. */
export function matchApp(app: any, term: string): AppMatch | null {
  const name = (app.name || '').toLowerCase()
  const domains: string[] = app.domains ?? []
  if (!term || name.startsWith(term)) return { rank: 0 }
  if (domains.includes(term)) return { rank: 0, domain: term }
  if (name.includes(term) || (app.projectName || app.project || '').toLowerCase().includes(term)) return { rank: 1 }
  const domain = domains.find((d) => d.startsWith(term)) ?? domains.find((d) => d.includes(term))
  return domain ? { rank: 2, domain } : null
}
