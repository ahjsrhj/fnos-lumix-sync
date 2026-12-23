// Vue is loaded globally by index.html.
const { createApp, reactive, ref, computed, watch, onMounted, onBeforeUnmount } = window.Vue
import { shared as ui, formatTime, formatClock, dismissToast, pushToast } from './core.js'
import { useLumixApi } from './api.js'
import { initFnosHostIntegration, setHostTitle, setHostExitTips, openInFileManager } from './trim.js'
import UiIcon from './icons.js'
import BoardView from './views/board.js'
import GalleryView from './views/gallery.js'
import ConnectionView from './views/connection.js'
import ActivityView from './views/activity.js'
import LogsView from './views/logs.js'
import SettingsModal from './views/settings.js'

const routes = { board: '/', gallery: '/gallery', connection: '/connection', activity: '/activity', logs: '/logs', settings: '/settings' }
const viewTitles = { board: '总览', gallery: '相机媒体', connection: '相机连接', activity: '同步记录', logs: '详细日志' }
const viewHints = {
  board: '连接相机 · 选择目录 · 增量备份',
  gallery: '浏览相机 SD 卡中的照片与视频，支持勾选或增量同步',
  connection: '局域网配对一次即可同步',
  activity: '同步进度与脱敏记录',
  logs: '连接与同步的逐步诊断记录',
}
const navItems = [
  { key: 'board', label: '总览', icon: 'grid' },
  { key: 'gallery', label: '相机媒体', icon: 'image' },
  { key: 'connection', label: '相机连接', icon: 'camera' },
  { key: 'activity', label: '同步记录', icon: 'activity' },
  { key: 'logs', label: '详细日志', icon: 'server' },
]

function applyTheme(theme) {
  const mode = theme === 'dark' ? 'dark' : 'light'
  document.documentElement.dataset.theme = mode
  const meta = document.querySelector('meta[name="theme-color"]')
  if (meta) meta.setAttribute('content', mode === 'dark' ? '#12100d' : '#f4f0ea')
}

function systemTheme() {
  return window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light'
}

function basePath() {
  return location.pathname
    .replace(/\/(gallery|connection|activity|settings|logs)\/?$/, '')
    .replace(/\/+$/, '')
}

function routeHref(view) {
  const base = basePath()
  if (routes[view] === '/') {
    return base || '/'
  }
  return `${base}${routes[view]}`
}

function viewFromLocation() {
  const path = location.pathname.replace(/\/+$/, '')
  return Object.keys(routes).find((key) => path.endsWith(routes[key]) && routes[key] !== '/') || 'board'
}

function pushView(view) {
  ui.view = view
  try {
    history.pushState({ view }, '', routeHref(view))
  } catch (error) {
    // Embedded contexts without history access keep the in-memory view switch.
  }
  window.scrollTo({ top: 0, behavior: 'instant' })
}

const App = {
  template: `
  <div class="app" :class="'view-' + ui.view">
    <aside class="sidebar">
      <button class="brand" @click="switchView('board')" aria-label="返回总览">
        <span class="brand-mark"><UiIcon name="camera"/></span>
        <span class="brand-text">
          <strong>松下同步</strong>
          <small>LUMIX · FNOS</small>
        </span>
      </button>

      <nav class="side-nav" aria-label="主导航">
        <button
          v-for="item in navItems"
          :key="item.key"
          :class="{active: ui.view === item.key}"
          :aria-current="ui.view === item.key ? 'page' : null"
          @click="switchView(item.key)"
        >
          <UiIcon :name="item.icon"/>
          <span class="nav-label">{{ item.label }}</span>
          <span v-if="item.key === 'activity' && task.state === 'running'" class="nav-live" aria-label="同步中"></span>
          <span v-else-if="item.key === 'activity' && task.failed" class="nav-badge">{{ task.failed }}</span>
        </button>
      </nav>

      <div class="side-section-label">同步</div>
      <button
        class="side-cta"
        :class="{'is-running': task.state === 'running', 'is-busy': syncStarting && task.state !== 'running'}"
        :disabled="syncStarting && task.state !== 'running'"
        @click="task.state === 'running' ? cancelTask() : onStartTask()"
      >
        <UiIcon :name="task.state === 'running' || (syncStarting && task.state !== 'running') ? 'refresh' : 'play'"/>
        <span>{{ syncStarting && task.state !== 'running' ? '正在启动…' : (task.state === 'running' ? '同步中 · 点击取消' : '立即同步') }}</span>
      </button>

      <div class="side-status">
        <div class="side-status-row">
          <i class="dot" :class="health.online ? 'ok' : 'off'"></i>
          <span class="lbl">服务</span>
          <strong>{{ health.online ? '运行中' : '不可用' }}</strong>
        </div>
        <div class="side-status-row">
          <i class="dot" :class="pairing.paired ? 'ok' : (pairingActive ? 'busy' : '')"></i>
          <span class="lbl">相机</span>
          <strong>{{ pairing.paired ? (pairing.camera || '已配对') : pairingLabel }}</strong>
        </div>
        <div class="side-status-row">
          <i class="dot" :class="task.state === 'running' ? 'busy' : ''"></i>
          <span class="lbl">上次</span>
          <strong>{{ formatTime(task.finishedAt) }}</strong>
        </div>
        <div class="side-status-row" v-if="config.targetDirectory">
          <UiIcon name="folder" :size="13"/>
          <strong :title="config.targetDirectory">{{ config.targetDirectory }}</strong>
        </div>
        <div class="side-version mono" v-if="health.version">v{{ health.version }}</div>
      </div>
    </aside>

    <div class="main">
      <header class="mobile-top">
        <button class="brand" @click="switchView('board')">
          <span class="brand-mark"><UiIcon name="camera"/></span>
          <span class="brand-text"><strong>松下同步</strong><small>LUMIX · FNOS</small></span>
        </button>
        <span class="spacer"></span>
        <button class="icon-btn" :class="{'is-spinning': ui.refreshing}" aria-label="刷新状态" @click="manualRefresh"><UiIcon name="refresh"/></button>
        <button class="icon-btn" aria-label="同步设置" @click="openSettings"><UiIcon name="settings"/></button>
      </header>

      <header class="topbar" :class="{'is-scrolled': scrolled}">
        <div class="topbar-title">
          <strong>{{ viewTitles[ui.view] || '总览' }}</strong>
          <small>{{ viewHints[ui.view] }}</small>
        </div>
        <span class="topbar-spacer"></span>
        <div class="topbar-actions">
          <button class="icon-btn" :class="{'is-spinning': ui.refreshing}" title="刷新状态" aria-label="刷新状态" @click="manualRefresh"><UiIcon name="refresh"/></button>
          <button class="btn btn-ghost btn-sm" @click="openSettings"><UiIcon name="settings"/>设置</button>
          <button
            class="btn btn-primary btn-sm"
            :class="{'is-busy': syncStarting || task.state === 'running'}"
            :disabled="syncStarting || task.state === 'running'"
            @click="onStartTask()"
          >
            <UiIcon :name="syncStarting || task.state === 'running' ? 'refresh' : 'play'"/>
            <span>{{ syncStarting ? '正在启动' : (task.state === 'running' ? '同步中' : '立即同步') }}</span>
          </button>
        </div>
      </header>

      <main class="stage">
        <Transition name="view" mode="out-in">
          <BoardView v-if="ui.view === 'board'" key="board" :config="config" :fs-context="fsContext" :host="host" :pairing="pairing" :task="task"
            :sync-starting="syncStarting"
            @start-task="onStartTask" @cancel-task="cancelTask" @open="switchView('connection')" @view="switchView" @edit="openSettings" @open-folder="openTargetFolder"/>
          <GalleryView v-else-if="ui.view === 'gallery'" key="gallery" :pairing="pairing" :config="config" :task="task"
            :sync-starting="syncStarting"
            :load-gallery="loadGallery" :thumb-url="thumbUrl" :delete-photos="deleteGalleryPhotos"
            @start-task="onGallerySync" @open-connection="switchView('connection')" @edit-settings="openSettings"/>
          <ConnectionView v-else-if="ui.view === 'connection'" key="connection" :pairing="pairing" :config="config" :pending-sync="syncQueued"
            @pair="pairingAction('start')" @cancel="onCancelPairing" @disconnect="onDisconnect" @edit="openSettings" @logs="switchView('logs')"/>
          <LogsView v-else-if="ui.view === 'logs'" key="logs" :load-logs="loadLogs" :stream-url="logStreamUrl"
            :clear-logs="clearLogs" :run-connection-test="runConnectionTest"/>
          <ActivityView v-else key="activity" :task="task" :config="config" :host="host" :sync-starting="syncStarting" @cancel="cancelTask" @open-folder="openTargetFolder" @start="onStartTask()"/>
        </Transition>
      </main>
    </div>

    <nav class="mobile-nav" aria-label="移动端导航">
      <button
        v-for="item in navItems"
        :key="item.key"
        :class="{active: ui.view === item.key}"
        @click="switchView(item.key)"
      >
        <span class="mnav-ico">
          <UiIcon :name="item.icon"/>
          <i class="mnav-dot" v-if="item.key === 'activity' && task.state === 'running'" aria-hidden="true"></i>
        </span>
        <span>{{ item.key === 'gallery' ? '媒体' : item.key === 'connection' ? '连接' : item.key === 'activity' ? '记录' : item.label }}</span>
      </button>
    </nav>

    <SettingsModal v-if="ui.modal === 'settings'" :config="config" :fs-context="fsContext" :base-path="appBasePath"
      :busy="task.state === 'running'" :save="saveConfig" :load-fs-context="loadFsContext"
      :list-fs-dir="listFsDir" :create-fs-dir="createFsDir"
      @close="closeSettings" @saved="refresh"/>

    <div class="toasts" aria-live="polite">
      <TransitionGroup name="toast">
        <div v-for="t in ui.toasts" :key="t.id" class="toast" :class="t.tone">
          <UiIcon :name="t.tone === 'ok' ? 'check' : t.tone === 'alert' ? 'alert' : t.tone === 'warn' ? 'alert' : 'info'"/>
          <span>{{ t.text }}</span>
          <button class="x" aria-label="关闭提示" @click="dismissToast(t.id)"><UiIcon name="close" :size="13"/></button>
        </div>
      </TransitionGroup>
    </div>
  </div>
`,
  components: { UiIcon, BoardView, GalleryView, ConnectionView, ActivityView, LogsView, SettingsModal },
  setup() {
    const { config, fsContext, pairing, task, health, error, setLanguage, loadConfig, loadFsContext, listFsDir, createFsDir, refresh: refreshApi, saveConfig, pairingAction, startTask, cancelTask, loadGallery, thumbUrl, deleteGalleryPhotos, loadLogs, logStreamUrl, clearLogs, runConnectionTest } = useLumixApi()
    const host = reactive({ connected: false, theme: 'light', language: '' })
    const appBasePath = basePath()
    const scrolled = ref(false)
    const pendingSyncIntent = ref(null)
    const syncStarting = ref(false)
    let disposeHost = null
    let syncIntentSequence = 0
    let completionBaselineReady = false
    let observedCompletionKey = ''
    let lastNotifiedCompletionKey = ''

    const pairingActive = computed(() => ['discovering', 'pairing', 'awaiting_confirmation'].includes(pairing.state))
    const syncQueued = computed(() => Boolean(pendingSyncIntent.value))
    const pairingLabel = computed(() => {
      if (pairing.paired) return '已配对'
      if (pairing.state === 'error') return '配对失败'
      if (pairingActive.value) return '配对中'
      return '未配对'
    })
    const closeSettings = () => {
      ui.modal = null
      if (location.pathname.endsWith('/settings')) pushView('board')
    }
    const openSettings = () => {
      ui.modal = 'settings'
      try { history.pushState({ view: 'settings' }, '', routeHref('settings')) } catch (error) { /* ignore */ }
    }

    const taskCompletionKey = (snapshot) => {
      if (!snapshot || snapshot.state !== 'completed' || !snapshot.finishedAt) return ''
      return `${snapshot.startedAt || ''}|${snapshot.finishedAt}`
    }
    const notifyAutoDisconnect = (snapshot, key) => {
      if (!key || key === lastNotifiedCompletionKey) return
      lastNotifiedCompletionKey = key
      if (snapshot && snapshot.autoDisconnected) {
        pushToast('同步完成，已自动断开相机连接，可在设置中调整。', 'ok', 7000)
      }
    }
    const establishCompletionBaseline = (snapshot) => {
      observedCompletionKey = taskCompletionKey(snapshot || task)
      completionBaselineReady = true
    }
    const refresh = async () => {
      const result = await refreshApi()
      if (!completionBaselineReady && result && result.taskOk) {
        establishCompletionBaseline(task)
      }
      return result
    }

    const normalizeSyncOptions = (options) => {
      const next = options && typeof options === 'object' ? { ...options } : {}
      if (!next.mode) next.mode = 'incremental'
      return next
    }
    const startSyncTask = async (options) => {
      const previousKey = taskCompletionKey(task)
      const result = await startTask(options)
      if (!result.ok) {
        pushToast(error.message || '无法启动同步，请稍后重试。', 'alert', 6000)
        return result
      }
      const snapshot = result.task || task
      const completedKey = taskCompletionKey(snapshot)
      if (!completionBaselineReady) {
        completionBaselineReady = true
        observedCompletionKey = previousKey
      }
      if (completedKey && completedKey !== previousKey) {
        observedCompletionKey = completedKey
        notifyAutoDisconnect(snapshot, completedKey)
      }
      return result
    }

    const manualRefresh = async () => {
      if (ui.refreshing) return
      ui.refreshing = true
      await refresh()
      setTimeout(() => { ui.refreshing = false }, 500)
    }

    const openTargetFolder = async () => {
      if (!config.targetDirectory) return
      await openInFileManager(config.targetDirectory, fsContext.appName || 'lumixsync')
    }

    const syncHostTitle = () => {
      let title = '松下同步'
      if (task.state === 'running') {
        const processed = (task.completed || 0) + (task.skipped || 0)
        const pct = task.discovered ? Math.min(100, Math.round((processed / task.discovered) * 100)) : 0
        title = `松下同步 · 同步中 ${pct}%`
      } else if (ui.view !== 'board' && viewTitles[ui.view]) {
        title = `松下同步 · ${viewTitles[ui.view]}`
      }
      setHostTitle(title, fsContext.appName || 'lumixsync')
    }

    watch(() => [ui.view, task.state, task.completed, task.skipped, task.failed, task.discovered], syncHostTitle)
    watch(() => task.state === 'running', (running) => {
      if (!host.connected) return
      if (running) {
        setHostExitTips({
          title: '照片和视频正在同步中',
          content: '同步任务将在后台继续运行，关闭页面后可随时重新打开查看进度。',
        }, fsContext.appName || 'lumixsync')
      } else {
        setHostExitTips(null, fsContext.appName || 'lumixsync')
      }
    })

    const pendingIntentCurrent = (intent) => Boolean(
      intent && pendingSyncIntent.value && pendingSyncIntent.value.sequence === intent.sequence
    )
    const clearPendingSync = (intent) => {
      if (!pendingIntentCurrent(intent)) return false
      pendingSyncIntent.value = null
      return true
    }
    const queuePendingSync = (options, phase = 'starting') => {
      const queued = { options: normalizeSyncOptions(options), sequence: ++syncIntentSequence, phase }
      pendingSyncIntent.value = queued
      return queued
    }
    const launchQueuedSync = async () => {
      const queued = pendingSyncIntent.value
      if (!queued || !(pairing.paired && pairing.connected)) return null
      if (!String(config.targetDirectory || '').trim()) {
        clearPendingSync(queued)
        pushView('board')
        pushToast('请先选择 NAS 保存目录，再开始同步。', 'warn', 6000)
        openSettings()
        return null
      }
      pendingSyncIntent.value = null
      pushView('board')
      pushToast('相机已连接，正在自动开始同步。', 'info')
      return await startSyncTask(queued.options)
    }
    const startQueuedSync = async () => {
      if (syncStarting.value || task.state === 'running') return null
      syncStarting.value = true
      try {
        return await launchQueuedSync()
      } finally {
        syncStarting.value = false
      }
    }

    // Sync needs a live camera session. When the camera is not paired or the
    // session was released after a completed sync, remember the exact task
    // options, start pairing, and let the pairing watcher launch it once ready.
    const ensurePairedThen = async (options) => {
      if (!String(config.targetDirectory || '').trim()) {
        pushToast('请先选择 NAS 保存目录，再开始同步。', 'warn', 6000)
        openSettings()
        return false
      }
      if (pairing.paired && pairing.connected) return true
      const queued = queuePendingSync(options, 'starting')
      if (pairingActive.value) {
        queued.phase = 'waiting'
        pushView('connection')
        pushToast('正在配对相机，配对完成后将自动开始同步。', 'info')
        return false
      }
      const result = await pairingAction('start')
      if (!pendingIntentCurrent(queued)) return false
      if (pairing.paired && pairing.connected) {
        pushView('board')
        await launchQueuedSync()
        return false
      }
      if (result && result.ok && pairingActive.value) {
        queued.phase = 'waiting'
        pushView('connection')
        pushToast('正在配对相机，配对完成后将自动开始同步。', 'info')
        return false
      }
      clearPendingSync(queued)
      pushView('connection')
      const message = result && result.ok
        ? '配对未进入等待状态，待执行的同步已取消。'
        : (error.message || '启动配对失败，待执行的同步已取消。')
      pushToast(message, 'alert', 6000)
      return false
    }
    const onStartTask = async (options) => {
      if (syncStarting.value || task.state === 'running') return
      syncStarting.value = true
      try {
        if (pendingSyncIntent.value && pairing.paired && pairing.connected) {
          await launchQueuedSync()
          return
        }
        const intent = normalizeSyncOptions(options)
        if (!await ensurePairedThen(intent)) return
        await startSyncTask(intent)
      } finally {
        syncStarting.value = false
      }
    }
    const onGallerySync = async (options) => {
      if (syncStarting.value || task.state === 'running') return
      syncStarting.value = true
      try {
        if (pendingSyncIntent.value && pairing.paired && pairing.connected) {
          const result = await launchQueuedSync()
          if (result && result.ok) pushView('activity')
          return
        }
        const intent = normalizeSyncOptions(options)
        if (!await ensurePairedThen(intent)) return
        const result = await startSyncTask(intent)
        if (result.ok) pushView('activity')
      } finally {
        syncStarting.value = false
      }
    }
    const onCancelPairing = async () => {
      const hadPending = Boolean(pendingSyncIntent.value)
      pendingSyncIntent.value = null
      const result = await pairingAction('cancel')
      if (hadPending) {
        pushToast('配对已取消，待执行的同步已取消。', 'warn', 6000)
      }
      return result
    }
    const onDisconnect = async () => {
      const result = await pairingAction('disconnect')
      pushToast(result && result.ok ? '已断开与相机的连接' : (error.message || '断开连接失败'), result && result.ok ? 'ok' : 'alert')
    }

    watch(() => [pairing.paired, pairing.connected, pairing.state], () => {
      if (pairing.paired && pairing.connected) {
        void startQueuedSync()
        return
      }
      if (!pendingSyncIntent.value) return
      const queued = pendingSyncIntent.value
      if (pairingActive.value) {
        if (queued.phase !== 'waiting') queued.phase = 'waiting'
        return
      }
      if (pairing.state === 'error') {
        if (clearPendingSync(queued)) {
          pushToast('配对失败，待执行的同步已取消。', 'alert', 6000)
        }
      } else if (pairing.state === 'idle' && queued.phase !== 'starting') {
        if (clearPendingSync(queued)) {
          pushToast('配对已取消或中断，待执行的同步已取消。', 'warn', 6000)
        }
      }
    })
    watch(() => [task.state, task.startedAt, task.finishedAt, task.autoDisconnected], () => {
      const key = taskCompletionKey(task)
      if (!key || !completionBaselineReady) return
      if (key === observedCompletionKey) return
      observedCompletionKey = key
      notifyAutoDisconnect(task, key)
    })

    ui.view = viewFromLocation()
    if (ui.view === 'settings') { pushView('board'); ui.modal = 'settings' }
    const onPop = () => { ui.view = viewFromLocation() }
    const onKey = (event) => { if (event.key === 'Escape' && ui.modal) closeSettings() }
    const onScroll = () => { scrolled.value = window.scrollY > 6 }
    let timer = 0
    const scheduleRefresh = () => {
      const fast = ['discovering', 'pairing', 'awaiting_confirmation'].includes(pairing.state) || task.state === 'running'
      timer = setTimeout(async () => {
        await refresh()
        if (timer) scheduleRefresh()
      }, fast ? 700 : 5000)
    }
    onMounted(() => {
      loadConfig().finally(() => loadFsContext())
      refresh().finally(scheduleRefresh)
      // Standalone browsers have no fnOS host: fall back to the OS colour scheme.
      applyTheme(systemTheme())
      if (window.matchMedia) {
        const query = window.matchMedia('(prefers-color-scheme: dark)')
        const onScheme = (event) => { if (!host.connected) applyTheme(event.matches ? 'dark' : 'light') }
        if (query.addEventListener) query.addEventListener('change', onScheme)
        else if (query.addListener) query.addListener(onScheme)
      }
      initFnosHostIntegration({
        appName: fsContext.appName || 'lumixsync',
        onTheme: (nextTheme) => {
          host.theme = nextTheme
          applyTheme(nextTheme)
        },
        onLanguage: (nextLang) => {
          const changed = host.language && host.language !== nextLang
          host.language = nextLang
          document.documentElement.lang = nextLang
          setLanguage(nextLang)
          if (changed) loadFsContext()
        },
      }).then((res) => {
        host.connected = Boolean(res && res.hostConnected)
        disposeHost = res && res.dispose ? res.dispose : null
        if (host.connected) syncHostTitle()
      })
      window.addEventListener('popstate', onPop)
      window.addEventListener('keydown', onKey)
      window.addEventListener('scroll', onScroll, { passive: true })
      onScroll()
    })
    onBeforeUnmount(() => {
      clearTimeout(timer)
      timer = 0
      if (disposeHost) {
        disposeHost()
        disposeHost = null
      }
      window.removeEventListener('popstate', onPop)
      window.removeEventListener('keydown', onKey)
      window.removeEventListener('scroll', onScroll)
    })
    return {
      ui, config, fsContext, host, appBasePath, pairing, task, health, error, formatTime, formatClock, navItems, viewTitles, viewHints,
      scrolled, pairingActive, pairingLabel, syncQueued, syncStarting, manualRefresh, dismissToast,
      refresh, saveConfig, loadFsContext, listFsDir, createFsDir, pairingAction, startTask, cancelTask, loadGallery, thumbUrl, deleteGalleryPhotos, loadLogs, logStreamUrl, clearLogs, runConnectionTest, onGallerySync, openTargetFolder,
      onDisconnect, onCancelPairing, onStartTask,
      switchView: pushView,
      openSettings: openSettings,
      closeSettings: closeSettings,
    }
  },
}

createApp(App).mount('#app')
