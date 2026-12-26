export async function launcherBackgroundFile(file) {
  const db = await new Promise((resolve, reject) => {
    const request = indexedDB.open('dockdog-launcher', 1)
    request.onupgradeneeded = () => request.result.createObjectStore('settings')
    request.onsuccess = () => resolve(request.result)
    request.onerror = () => reject(request.error)
  })
  try {
    return await new Promise((resolve, reject) => {
      const transaction = db.transaction('settings', file === undefined ? 'readonly' : 'readwrite')
      const store = transaction.objectStore('settings')
      const request = file === undefined ? store.get('background')
        : file === null ? store.delete('background') : store.put(file, 'background')
      transaction.oncomplete = () => resolve(request.result)
      transaction.onabort = () => reject(transaction.error)
    })
  } finally {
    db.close()
  }
}
