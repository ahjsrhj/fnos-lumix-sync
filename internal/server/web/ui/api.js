// Vue is loaded globally by index.html (vendored vue.global.prod.js).
const { reactive } = window.Vue

const base = location.pathname
  .replace(/\/(gallery|connection|activity|settings)\/?$/, '')
  .replace(/\/+$/, '')

export function useLumixApi() {
  const config = reactive({ cameraAddress: '', discoveryMethod: 'manual', targetDirectory: '', syncType: 'photos', concurrency: 1 })
  const pairing = reactive({ state: 'idle', message: '正在读取相机状态。', paired: false, connected: false, camera: '' })
  const task = reactive({ state: 'idle', discovered: 0, completed: 0, skipped: 0, failed: 0 })
  const health = reactive({ version: '', online: false })
  const error = reactive({ message: '' })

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

  let busy = false
  async function refresh() {
    if (busy) return
    busy = true
    try {
      const [h, p, t] = await Promise.all([api('/health'), api('/api/pairing'), api('/api/task')])
      health.version = h.version || ''
      health.online = h.status === 'ok'
      apply(pairing, p)
      apply(task, t)
    } catch (err) {
      health.online = false
    } finally {
      busy = false
    }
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
      return {
        ok: false,
        message: '保存失败：请检查目标目录是否为绝对路径、并发数是否在 1–8 之间，并确认没有正在同步的任务。',
      }
    }
  }

  async function pairingAction(action) {
    try {
      apply(pairing, await api(`/api/pairing?action=${action}`, {
        method: 'POST',
        headers: { 'X-Requested-With': 'XMLHttpRequest' },
      }))
    } catch (err) {
      error.message = action === 'cancel' ? '取消配对失败，请稍后重试。' : '启动配对失败，请稍后重试。'
    }
    await refresh()
  }

  async function startTask(options) {
    try {
      const fetchOptions = {
        method: 'POST',
        headers: { 'X-Requested-With': 'XMLHttpRequest' },
      }
      if (options && (options.mode || (options.itemIds && options.itemIds.length))) {
        fetchOptions.headers['Content-Type'] = 'application/json'
        fetchOptions.body = JSON.stringify(options)
      }
      apply(task, await api('/api/task?action=start', fetchOptions))
      error.message = ''
    } catch (err) {
      error.message = '无法启动同步：请确认相机已配对、目标目录已设置。'
    }
    await refresh()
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

  function thumbUrl(id, size = 'thumb') {
    const params = new URLSearchParams({ id: String(id), size })
    return `${base}/api/gallery/thumb?${params.toString()}`
  }

  async function cancelTask() {
    try {
      await api('/api/task?action=cancel', { method: 'POST', headers: { 'X-Requested-With': 'XMLHttpRequest' } })
      task.cancelActive = true
    } catch (err) {
      error.message = '取消同步失败，请稍后重试。'
    }
    await refresh()
  }

  return { config, pairing, task, health, error, refresh, loadConfig, saveConfig, pairingAction, startTask, cancelTask, loadGallery, thumbUrl }
}
