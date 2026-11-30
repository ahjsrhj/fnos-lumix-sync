// Vue is loaded globally by index.html.
const { createApp, onMounted, onBeforeUnmount } = window.Vue
import { shared as ui, formatTime, formatClock } from './core.js'
import { useLumixApi } from './api.js'
import UiIcon from './icons.js'
import BoardView from './views/board.js'
import GalleryView from './views/gallery.js'
import ConnectionView from './views/connection.js'
import ActivityView from './views/activity.js'
import SettingsModal from './views/settings.js'

const routes = { board: '/', gallery: '/gallery', connection: '/connection', activity: '/activity', settings: '/settings' }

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
}



const App = {
  template: `
  <div class="app">
    <header class="topbar">
      <div class="brand">
        <span class="brand-star" aria-hidden="true">✦</span>
        <span class="brand-name">LUMIX Sync<small>PANASONIC · FNOS</small></span>
      </div>
      <nav class="tabs" aria-label="视图">
        <button :class="{active: ui.view === 'board'}" @click="switchView('board')"><UiIcon name="grid"/>总览</button>
        <button :class="{active: ui.view === 'gallery'}" @click="switchView('gallery')"><UiIcon name="image"/>相机照片</button>
        <button :class="{active: ui.view === 'connection'}" @click="switchView('connection')"><UiIcon name="camera"/>相机连接</button>
        <button :class="{active: ui.view === 'activity'}" @click="switchView('activity')"><UiIcon name="activity"/>同步记录<span class="tab-badge" v-if="task.state === 'running'" aria-label="同步中">●</span></button>
      </nav>
      <div class="actions">
        <button class="ghost icon" title="刷新状态" aria-label="刷新状态" @click="refresh"><UiIcon name="refresh"/></button>
        <button class="primary" :disabled="task.state === 'running'" @click="startTask()"><UiIcon name="play"/>立即同步</button>
      </div>
    </header>

    <div class="statline">
      <span class="eyebrow">相机</span><strong>{{ config.cameraAddress || '自动发现' }}</strong>
      <span class="divider"></span><span class="muted">上次同步</span><strong>{{ formatTime(task.finishedAt) }}</strong>
      <span class="divider"></span><span class="muted">版本</span><strong>{{ health.version || '—' }}</strong>
      <span class="divider"></span><span class="muted">服务</span><strong>{{ health.online ? '运行中' : '不可用' }}</strong>
    </div>

    <BoardView v-if="ui.view === 'board'" :config="config" :pairing="pairing" :task="task"
      @start-task="startTask" @cancel-task="cancelTask" @open="switchView('connection')" @view="switchView" @edit="openSettings"/>
    <GalleryView v-if="ui.view === 'gallery'" :pairing="pairing" :config="config" :task="task"
      :load-gallery="loadGallery" :thumb-url="thumbUrl"
      @start-task="onGallerySync" @open-connection="switchView('connection')" @edit-settings="openSettings"/>
    <ConnectionView v-if="ui.view === 'connection'" :pairing="pairing" :config="config"
      @pair="pairingAction('start')" @cancel="pairingAction('cancel')" @edit="openSettings"/>
    <ActivityView v-if="ui.view === 'activity'" :task="task" @cancel="cancelTask"/>

    <footer class="logbar" @click="switchView('activity')">
      <span class="log-dot" :class="'st-' + task.state"></span>
      <span class="mono">{{ task.state === 'running' ? 'SESSION LIVE' : 'SESSION' }}</span>
      <span class="log-msg">{{ error.message || task.lastError || pairing.message }}</span>
      <span class="mono">{{ formatClock(task.startedAt) }}</span>
      <UiIcon name="chevron"/>
    </footer>

    <SettingsModal v-if="ui.modal === 'settings'" :config="config" :busy="task.state === 'running'" :save="saveConfig"
      @close="closeSettings" @saved="refresh"/>
  </div>
`,
  components: { UiIcon, BoardView, GalleryView, ConnectionView, ActivityView, SettingsModal },
  setup() {
    const { config, pairing, task, health, error, loadConfig, refresh, saveConfig, pairingAction, startTask, cancelTask, loadGallery, thumbUrl } = useLumixApi()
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
      loadConfig()
      refresh().finally(() => scheduleRefresh())
      window.addEventListener('popstate', onPop)
      window.addEventListener('keydown', onKey)
    })
    onBeforeUnmount(() => {
      clearTimeout(timer)
      timer = 0
      window.removeEventListener('popstate', onPop)
      window.removeEventListener('keydown', onKey)
    })
    return {
      ui, config, pairing, task, health, error, formatTime, formatClock,
      refresh, saveConfig, pairingAction, startTask, cancelTask, loadGallery, thumbUrl, onGallerySync,
      switchView: pushView,
      openSettings: openSettings,
      closeSettings: closeSettings,
    }
  },
}

createApp(App).mount('#app')
