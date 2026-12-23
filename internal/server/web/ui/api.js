// Vue is loaded globally by index.html (vendored vue.global.prod.js).
const { reactive } = window.Vue

const base = location.pathname
  .replace(/\/(gallery|connection|activity|settings|logs)\/?$/, '')
  .replace(/\/+$/, '')

export function useLumixApi() {
  const config = reactive({
    cameraAddress: '',
    discoveryMethod: 'manual',
    targetDirectory: '',
    syncType: 'photos',
    concurrency: 1,
    autoDisconnectAfterSync: true,
  })
  const fsContext = reactive({ loaded: false, inFnos: false, openApiAvailable: false, appName: 'lumixsync', isAdmin: false, uid: 0, authorizedPaths: [], target: null })
  const pairing = reactive({ state: 'idle', message: '正在读取相机状态。', paired: false, connected: false, camera: '' })
  const task = reactive({ state: 'idle', phase: '', discovered: 0, completed: 0, skipped: 0, failed: 0, current: null, files: [], autoDisconnected: false })
  const health = reactive({ version: '', online: false })
  const error = reactive({ message: '' })
  let preferredLang = ''

  function setLanguage(lang) {
    preferredLang = typeof lang === 'string' ? lang.trim() : ''
  }

  function currentLang() {
    return preferredLang || (typeof navigator !== 'undefined' && navigator.language) || 'zh-CN'
  }

  async function api(path, options) {
    const response = await fetch(base + path, { cache: 'no-store', ...options })
    if (!response.ok) {
      const text = await response.text()
      throw Error((text || '').trim() || `HTTP ${response.status}`)
    }
    return response.json()
  }

  // Mirrors the server payload into a reactive object: fills new fields, drops absent ones.
  function apply(target, next) {
    for (const key of Object.keys(next)) target[key] = next[key]
    for (const key of Object.keys(target)) if (!(key in next)) delete target[key]
  }

  const snapshotVersion = {
    pairing: { read: 0, write: 0 },
    task: { read: 0, write: 0 },
  }

  function beginSnapshotWrite(kind) {
    snapshotVersion[kind].write += 1
    return snapshotVersion[kind].write
  }

  function commitSnapshotWrite(kind, version, target, snapshot) {
    if (snapshotVersion[kind].write !== version) return false
    snapshotVersion[kind].write += 1
    apply(target, snapshot)
    return true
  }

  async function refresh() {
    const pairingWriteVersion = snapshotVersion.pairing.write
    const taskWriteVersion = snapshotVersion.task.write
    const pairingReadVersion = ++snapshotVersion.pairing.read
    const taskReadVersion = ++snapshotVersion.task.read
    const [healthResult, pairingResult, taskResult] = await Promise.allSettled([
      api('/health'),
      api('/api/pairing'),
      api('/api/task'),
    ])
    let healthOk = false
    let pairingOk = false
    let taskOk = false

    if (healthResult.status === 'fulfilled') {
      const next = healthResult.value
      health.version = next.version || ''
      health.online = next.status === 'ok'
      healthOk = true
    } else {
      health.online = false
    }
    if (
      pairingResult.status === 'fulfilled' &&
      snapshotVersion.pairing.write === pairingWriteVersion &&
      snapshotVersion.pairing.read === pairingReadVersion
    ) {
      apply(pairing, pairingResult.value)
      pairingOk = true
    }
    if (
      taskResult.status === 'fulfilled' &&
      snapshotVersion.task.write === taskWriteVersion &&
      snapshotVersion.task.read === taskReadVersion
    ) {
      apply(task, taskResult.value)
      taskOk = true
    }
    return { healthOk, pairingOk, taskOk }
  }

  let configBusy = false
  async function loadConfig() {
    if (configBusy) return
    configBusy = true
    try {
      apply(config, await api('/api/config'))
    } catch (err) {
      error.message = '读取设置失败。'
    } finally {
      configBusy = false
    }
  }

  async function loadFsContext(targetOverride) {
    try {
      const params = new URLSearchParams()
      if (typeof targetOverride === 'string' && targetOverride.trim()) {
        params.set('target', targetOverride.trim())
      }
      params.set('lang', currentLang())
      const query = params.toString()
      const data = await api('/api/fs/context' + (query ? `?${query}` : ''))
      fsContext.loaded = true
      fsContext.inFnos = Boolean(data.inFnos)
      fsContext.openApiAvailable = Boolean(data.openApiAvailable)
      fsContext.appName = data.appName || 'lumixsync'
      fsContext.isAdmin = Boolean(data.isAdmin)
      fsContext.uid = Number(data.uid || 0)
      fsContext.authorizedPaths = Array.isArray(data.authorizedPaths) ? data.authorizedPaths : []
      fsContext.target = data.target || null
      return data
    } catch (err) {
      return null
    }
  }

  async function listFsDir(path) {
    const params = new URLSearchParams({ path: String(path || ''), lang: currentLang() })
    return api(`/api/fs/list?${params.toString()}`)
  }

  async function createFsDir(parent, name) {
    const params = new URLSearchParams({ lang: currentLang() })
    return api(`/api/fs/mkdir?${params.toString()}`, {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        'X-Requested-With': 'XMLHttpRequest',
      },
      body: JSON.stringify({ parent, name }),
    })
  }

  async function saveConfig(next) {
    try {
      apply(config, await api('/api/config', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(next),
      }))
      error.message = ''
      return { ok: true }
    } catch (err) {
      const serverMsg = err && err.message ? err.message.trim() : ''
      return {
        ok: false,
        message: serverMsg && /[\u4e00-\u9fa5]/.test(serverMsg)
          ? serverMsg
          : '保存失败：请确认所选目录有写入权限、并发数在 1–8 之间，且没有正在同步的任务。',
      }
    }
  }

  async function pairingAction(action) {
    const version = beginSnapshotWrite('pairing')
    let ok = false
    try {
      const snapshot = await api(`/api/pairing?action=${action}`, {
        method: 'POST',
        headers: { 'X-Requested-With': 'XMLHttpRequest' },
      })
      ok = true
      if (commitSnapshotWrite('pairing', version, pairing, snapshot)) {
        error.message = ''
      }
    } catch (err) {
      if (snapshotVersion.pairing.write === version) {
        if (action === 'cancel') error.message = '取消配对失败，请稍后重试。'
        else if (action === 'disconnect') error.message = '断开连接失败：请先等待同步任务结束。'
        else error.message = '启动配对失败，请稍后重试。'
      }
    }
    await refresh()
    return { ok }
  }

  async function startTask(options) {
    const version = beginSnapshotWrite('task')
    let ok = false
    try {
      const fetchOptions = {
        method: 'POST',
        headers: { 'X-Requested-With': 'XMLHttpRequest' },
      }
      if (options && (options.mode || (options.itemIds && options.itemIds.length))) {
        fetchOptions.headers['Content-Type'] = 'application/json'
        fetchOptions.body = JSON.stringify(options)
      }
      const snapshot = await api('/api/task?action=start', fetchOptions)
      ok = true
      if (commitSnapshotWrite('task', version, task, snapshot)) {
        error.message = ''
      }
    } catch (err) {
      if (snapshotVersion.task.write === version) {
        const serverMsg = err && err.message ? err.message.trim() : ''
        error.message = serverMsg && /[\u4e00-\u9fa5]/.test(serverMsg)
          ? serverMsg
          : '无法启动同步：请确认相机已配对、目标目录已选择并可写入。'
      }
    }
    await refresh()
    return { ok, task: { ...task } }
  }

  async function loadGallery({ objectId = '0', start = 0, limit = 24, order = 'desc', refresh: force = false } = {}) {
    const params = new URLSearchParams({
      objectId: String(objectId || '0'),
      start: String(start || 0),
      limit: String(limit || 24),
      order: order === 'asc' ? 'asc' : 'desc',
    })
    if (force) params.set('refresh', '1')
    return api(`/api/gallery?${params.toString()}`)
  }

  function thumbUrl(id, size = 'thumb', sourceHint = '') {
    const params = new URLSearchParams({ id: String(id), size })
    if (sourceHint) params.set('src', String(sourceHint))
    return `${base}/api/gallery/thumb?${params.toString()}`
  }

  async function deleteGalleryPhotos({ itemIds, target }) {
    return api('/api/gallery/delete', {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        'X-Requested-With': 'XMLHttpRequest',
      },
      body: JSON.stringify({ itemIds, target }),
    })
  }

  async function cancelTask() {
    const version = beginSnapshotWrite('task')
    let ok = false
    try {
      const result = await api('/api/task?action=cancel', { method: 'POST', headers: { 'X-Requested-With': 'XMLHttpRequest' } })
      ok = true
      if (snapshotVersion.task.write === version) {
        snapshotVersion.task.write += 1
        task.cancelActive = Boolean(result && result.cancelled)
        error.message = ''
      }
    } catch (err) {
      if (snapshotVersion.task.write === version) {
        error.message = '取消同步失败，请稍后重试。'
      }
    }
    await refresh()
    return { ok, task: { ...task } }
  }

  // Diagnostic log pages: no cursor returns the newest page, `before` pages backwards,
  // and `after` fetches entries newer than the last sequence already held.
  async function loadLogs({ after, before, limit = 500, level = '', scope = '' } = {}) {
    const params = new URLSearchParams({ limit: String(limit || 500) })
    if (after !== undefined && after !== null) params.set('after', String(after || 0))
    if (before !== undefined && before !== null) params.set('before', String(before || 0))
    if (level) params.set('level', level)
    if (scope) params.set('scope', scope)
    return api(`/api/logs?${params.toString()}`)
  }

  function logStreamUrl(after = 0) {
    return `${base}/api/logs/stream?after=${encodeURIComponent(String(after || 0))}`
  }

  async function clearLogs() {
    return api('/api/logs', { method: 'DELETE', headers: { 'X-Requested-With': 'XMLHttpRequest' } })
  }

  async function runConnectionTest() {
    return api('/api/connection-test', { method: 'POST', headers: { 'X-Requested-With': 'XMLHttpRequest' } })
  }

  return { config, fsContext, pairing, task, health, error, setLanguage, refresh, loadConfig, loadFsContext, listFsDir, createFsDir, saveConfig, pairingAction, startTask, cancelTask, loadGallery, thumbUrl, deleteGalleryPhotos, loadLogs, logStreamUrl, clearLogs, runConnectionTest }
}
