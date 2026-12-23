/** Match an upstream base URL belonging to the xcpcai relay. */
export function isXcpcaiBaseUrl(raw: string): boolean {
  const trimmed = (raw || '').trim()
  if (!trimmed) return false
  const candidate = trimmed.includes('://') ? trimmed : `https://${trimmed}`
  try {
    const host = new URL(candidate).hostname.toLowerCase().replace(/\.$/, '')
    return host.includes('xcpcai')
  } catch {
    return false
  }
}
