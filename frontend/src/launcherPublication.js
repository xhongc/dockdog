export function launcherAddressSuggestions(containers, hostname) {
  const addresses = new Set()
  for (const container of containers) {
    if (container.state !== 'running') continue
    for (const binding of (container.ports || '').split(',')) {
      const match = /:(\d+)->(\d+)\/tcp$/.exec(binding.trim())
      if (!match) continue
      const [, port, target] = match
      const scheme = port === '443' || target === '443' ? 'https' : 'http'
      addresses.add(new URL(`${scheme}://${hostname}:${port}`).href)
    }
  }
  return [...addresses]
}
