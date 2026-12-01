// Vue is loaded globally by index.html.
const { createApp, reactive, watch, onMounted, onBeforeUnmount } = window.Vue
import { shared as ui, formatTime, formatClock } from './core.js'
import { useLumixApi } from './api.js'
import { initFnosHostIntegration, setHostTitle, setHostExitTips, openInFileManager } from './trim.js'
import UiIcon from './icons.js'
import BoardView from './views/board.js'
import GalleryView from './views/gallery.js'
import ConnectionView from './views/connection.js'
import ActivityView from './views/activity.js'
import SettingsModal from './views/settings.js'

const routes = { board: '/', gallery: '/gallery', connection: '/connection', activity: '/activity', settings: '/settings' }
const viewTitles = { board: '总览', gallery: '相机照片', connection: '相机连接', activity: '同步记录' }

function applyTheme(theme) {
  const mode = theme === 'dark' ? 'dark' : 'light'
  document.documentElement.dataset.theme = mode
  const meta = document.querySelector('meta[name="theme-color"]')
  if (meta) meta.setAttribute('content', mode === 'dark' ? '#14110e' : '#f4efe6')
}

function basePath() {
  return location.pathname
    .replace(/\/(gallery|connection|activity|settings)\/?$/, '')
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
    <header class="topbar">
      <div class="brand" @click="switchView('board')" role="button" tabindex="0" @keydown.enter="switchView('board')">
        <span class="brand-star" aria-hidden="true">✦</span>
        <span class="brand-name">
          <strong>松下同步</strong>
          <small>LUMIX · FNOS</small>
        </span>
      </div>

      <nav class="tabs" aria-label="视图">
        <button :class="{active: ui.view === 'board'}" @click="switchView('board')"><UiIcon name="grid"/><span>总览</span></button>
        <button :class="{active: ui.view === 'gallery'}" @click="switchView('gallery')"><UiIcon name="image"/><span>相机照片</span></button>
        <button :class="{active: ui.view === 'connection'}" @click="switchView('connection')"><UiIcon name="camera"/><span>相机连接</span></button>
        <button :class="{active: ui.view === 'activity'}" @click="switchView('activity')"><UiIcon name="activity"/><span>同步记录</span><span class="tab-badge" v-if="task.state === 'running'" aria-label="同步中">●</span></button>
      </nav>

      <div class="actions">
        <button class="ghost icon" title="刷新状态" aria-label="刷新状态" @click="refresh"><UiIcon name="refresh"/></button>
        <button class="ghost icon" title="同步设置" aria-label="同步设置" @click="openSettings"><UiIcon name="settings"/></button>
        <button class="primary sync-cta" :disabled="task.state === 'running'" @click="startTask()">
          <UiIcon :name="task.state === 'running' ? 'activity' : 'play'"/>
          <span>{{ task.state === 'running' ? '同步中' : '立即同步' }}</span>
        </button>
      </div>
    </header>

    <div class="statline">
      <span class="stat-pill" :class="health.online ? 'is-online' : 'is-offline'">
        <i class="status-dot"></i>
        <span>{{ health.online ? '服务运行中' : '服务不可用' }}</span>
      </span>
      <span class="stat-item"><span class="muted">相机</span><strong>{{ config.cameraAddress || '自动发现' }}</strong></span>
      <span class="divider"></span>
      <span class="stat-item stat-sync"><span class="muted">上次同步</span><strong>{{ formatTime(task.finishedAt) }}</strong></span>
      <span class="stat-version mono" v-if="health.version">{{ health.version }}</span>
    </div>

    <main class="main-stage">
      <BoardView v-if="ui.view === 'board'" :config="config" :fs-context="fsContext" :host="host" :pairing="pairing" :task="task"
        @start-task="startTask" @cancel-task="cancelTask" @open="switchView('connection')" @view="switchView" @edit="openSettings" @open-folder="openTargetFolder"/>
      <GalleryView v-if="ui.view === 'gallery'" :pairing="pairing" :config="config" :task="task"
        :load-gallery="loadGallery" :thumb-url="thumbUrl" :delete-photos="deleteGalleryPhotos"
        @start-task="onGallerySync" @open-connection="switchView('connection')" @edit-settings="openSettings"/>
      <ConnectionView v-if="ui.view === 'connection'" :pairing="pairing" :config="config"
        @pair="pairingAction('start')" @cancel="pairingAction('cancel')" @edit="openSettings"/>
      <ActivityView v-if="ui.view === 'activity'" :task="task" :config="config" :host="host" @cancel="cancelTask" @open-folder="openTargetFolder"/>
    </main>

    <footer class="logbar" @click="switchView('activity')" role="button" tabindex="0" @keydown.enter="switchView('activity')">
      <span class="log-dot" :class="'st-' + task.state"></span>
      <span class="mono log-label">{{ task.state === 'running' ? 'LIVE' : 'SESSION' }}</span>
      <span class="log-msg">{{ error.message || task.lastError || pairing.message }}</span>
      <span class="mono log-clock">{{ formatClock(task.startedAt) }}</span>
      <UiIcon name="chevron"/>
    </footer>

    <nav class="mobile-nav" aria-label="移动端导航">
      <button :class="{active: ui.view === 'board'}" @click="switchView('board')">
        <span class="mnav-ico"><UiIcon name="grid"/></span>
        <span>总览</span>
      </button>
      <button :class="{active: ui.view === 'gallery'}" @click="switchView('gallery')">
        <span class="mnav-ico"><UiIcon name="image"/></span>
        <span>照片</span>
      </button>
      <button :class="{active: ui.view === 'connection'}" @click="switchView('connection')">
        <span class="mnav-ico"><UiIcon name="camera"/></span>
        <span>连接</span>
      </button>
      <button :class="{active: ui.view === 'activity'}" @click="switchView('activity')">
        <span class="mnav-ico">
          <UiIcon name="activity"/>
          <i class="mnav-dot" v-if="task.state === 'running'" aria-hidden="true"></i>
        </span>
        <span>记录</span>
      </button>
    </nav>

    <SettingsModal v-if="ui.modal === 'settings'" :config="config" :fs-context="fsContext" :base-path="appBasePath"
      :busy="task.state === 'running'" :save="saveConfig" :load-fs-context="loadFsContext"
      :list-fs-dir="listFsDir" :create-fs-dir="createFsDir"
      @close="closeSettings" @saved="refresh"/>
  </div>
`,
  components: { UiIcon, BoardView, GalleryView, ConnectionView, ActivityView, SettingsModal },
  setup() {
    const { config, fsContext, pairing, task, health, error, setLanguage, loadConfig, loadFsContext, listFsDir, createFsDir, refresh, saveConfig, pairingAction, startTask, cancelTask, loadGallery, thumbUrl, deleteGalleryPhotos } = useLumixApi()
    const host = reactive({ connected: false, theme: 'light', language: '' })
    const appBasePath = basePath()
    let disposeHost = null

    const openTargetFolder = async () => {
      if (!config.targetDirectory) return
      await openInFileManager(config.targetDirectory, fsContext.appName || 'lumixsync')
    }

    const syncHostTitle = () => {
      let title = '松下同步'
      if (task.state === 'running') {
        const done = (task.completed || 0) + (task.skipped || 0) + (task.failed || 0)
        const pct = task.discovered ? Math.min(100, Math.round((done / task.discovered) * 100)) : 0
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
          title: '照片正在同步中',
          content: '同步任务将在后台继续运行，关闭页面后可随时重新打开查看进度。',
        }, fsContext.appName || 'lumixsync')
      } else {
        setHostExitTips(null, fsContext.appName || 'lumixsync')
      }
    })
    const onGallerySync = async (options) => {
      await startTask(options)
      if (!error.message) pushView('activity')
    }
    ui.view = viewFromLocation()
    if (ui.view === 'settings') { pushView('board'); ui.modal = 'settings' }
    const closeSettings = () => {
      ui.modal = null
      if (location.pathname.endsWith('/settings')) pushView('board')
    }
    const openSettings = () => {
      ui.modal = 'settings'
      try { history.pushState({ view: 'settings' }, '', routeHref('settings')) } catch (error) { /* ignore */ }
    }
    const onPop = () => { ui.view = viewFromLocation() }
    const onKey = (event) => { if (event.key === 'Escape' && ui.modal) closeSettings() }
    let timer = 0
    const scheduleRefresh = () => {
      const fast = ['discovering', 'pairing', 'awaiting_confirmation'].includes(pairing.state) || task.state === 'running'
      timer = setTimeout(async () => {
        await refresh()
        if (timer) scheduleRefresh()
      }, fast ? 1000 : 5000)
    }
    onMounted(() => {
      loadConfig().finally(() => loadFsContext())
      refresh().finally(() => scheduleRefresh())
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
    })
    return {
      ui, config, fsContext, host, appBasePath, pairing, task, health, error, formatTime, formatClock,
      refresh, saveConfig, loadFsContext, listFsDir, createFsDir, pairingAction, startTask, cancelTask, loadGallery, thumbUrl, deleteGalleryPhotos, onGallerySync, openTargetFolder,
      switchView: pushView,
      openSettings: openSettings,
      closeSettings: closeSettings,
    }
  },
}

createApp(App).mount('#app')
