export function deploymentPublicationDraft(project, accessUrls, hostname) {
  const addresses = new Set()
  for (const value of accessUrls) {
    try {
      const address = new URL(value)
      if (!['http:', 'https:'].includes(address.protocol)) continue
      address.hostname = hostname
      addresses.add(address.href)
    } catch {
      continue
    }
  }
  return {
    publish: true,
    name: project.slice(0, 60),
    url: addresses.size === 1 ? addresses.values().next().value : '',
    addresses: [...addresses],
  }
}
