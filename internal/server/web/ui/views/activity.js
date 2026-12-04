// Vue is loaded globally by index.html.
const { computed } = window.Vue
import UiIcon from '../icons.js'
import { AnimNumber, formatTime, formatClock, formatDuration, taskLabels } from '../core.js'

export default {
  name: 'ActivityView',
  components: { UiIcon, AnimNumber },
  props: { task: Object, config: Object, host: Object },
  emits: ['cancel', 'open-folder', 'start'],
  setup(props) {
    const running = computed(() => props.task.state === 'running')
    const done = computed(() => (props.task.completed || 0) + (props.task.skipped || 0) + (props.task.failed || 0))
    const pct = computed(() => {
      if (props.task.state === 'completed') return 100
      if (!props.task.discovered) return 0
      return Math.min(100, Math.round((done.value / props.task.discovered) * 100))
    })
    const started = computed(() => !props.task.startedAt || props.task.startedAt.startsWith('0001'))
    const lines = computed(() => {
      if (started.value) return []
      const entries = [{ time: formatClock(props.task.startedAt), tone: 'info', text: `同步任务已启动，目标 ${props.task.discovered} 个文件。` }]
      if (props.task.completed) entries.push({ time: '', tone: 'ok', text: `已完成 ${props.task.completed} 个文件，已写入目标目录。` })
      if (props.task.skipped) entries.push({ time: '', tone: 'muted', text: `跳过 ${props.task.skipped} 个文件（已存在或不在同步范围）。` })
      if (props.task.failed) entries.push({ time: '', tone: 'alert', text: `${props.task.failed} 个文件失败，未覆盖目标目录中的任何文件。` })
      if (props.task.lastError) entries.push({ time: '', tone: 'alert', text: props.task.lastError })
      if (props.task.finishedAt && !running.value) entries.push({ time: formatClock(props.task.finishedAt), tone: 'ok', text: `任务结束：${taskLabels[props.task.state] || props.task.state}。` })
      if (running.value) entries.push({ time: '', tone: 'busy', text: '正在读取相机图库，进度每 5 秒刷新。' })
      return entries
    })
    return { running, pct, started, lines, taskLabels, formatTime, formatDuration, formatClock }
  },
  template: `
<section class="page">
  <header class="page-head">
    <div class="page-head-copy">
      <h2>同步记录</h2>
      <p>仅展示脱敏信息，不包含相机凭据与完整文件路径。</p>
    </div>
    <div class="page-head-actions">
      <button class="btn btn-ghost btn-sm" v-if="host && host.connected && config && config.targetDirectory" @click="$emit('open-folder')"><UiIcon name="folder"/>打开保存目录</button>
      <button class="btn btn-danger-ghost btn-sm" v-if="running" @click="$emit('cancel')"><UiIcon name="stop"/>取消同步</button>
    </div>
  </header>

  <div class="log-summary">
    <div class="stat"><span>状态</span><strong :class="'t-' + task.state">{{ taskLabels[task.state] || task.state }}</strong></div>
    <div class="stat"><span>进度</span><strong><AnimNumber :value="pct"/>%</strong></div>
    <div class="stat"><span>开始</span><strong class="mono">{{ formatClock(task.startedAt) }}</strong></div>
    <div class="stat"><span>耗时</span><strong>{{ formatDuration(task.startedAt, running ? '' : task.finishedAt) }}</strong></div>
    <div class="stat"><span>上次完成</span><strong>{{ formatTime(task.finishedAt) }}</strong></div>
  </div>

  <div class="progress" :class="{'is-running': running}" v-if="!started" :style="{'--pct': pct + '%'}"><i></i></div>

  <div class="terminal" v-if="!started">
    <div class="terminal-bar">
      <span class="lights"><i></i><i></i><i></i></span>
      <span class="mono">lumixsync · session</span>
      <span class="spacer"></span>
      <span class="mono">{{ running ? 'LIVE' : 'IDLE' }}</span>
    </div>
    <div class="terminal-scroll">
      <div v-for="(l, i) in lines" :key="i" class="log-line" :class="'tone-' + l.tone" :style="{'animation-delay': i * 40 + 'ms'}">
        <span class="log-meta">
          <span class="log-time mono">{{ l.time || '—' }}</span>
          <span class="log-tag mono">{{ l.tone === 'alert' ? 'WARN' : l.tone === 'busy' ? 'LIVE' : l.tone === 'ok' ? 'OK' : 'INFO' }}</span>
        </span>
        <span class="log-text">{{ l.text }}</span>
      </div>
    </div>
    <footer class="terminal-foot mono">
      <span>LUMIX SYNC · SESSION {{ running ? 'LIVE' : 'IDLE' }}</span>
      <span>每 5 秒自动刷新</span>
    </footer>
  </div>

  <div class="card" v-else>
    <div class="empty">
      <span class="empty-ico"><UiIcon name="clock"/></span>
      <strong>还没有同步记录</strong>
      <p>配对相机并选择保存目录后，在总览页点击「开始同步」即可，这里会实时显示进度与结果。</p>
      <div class="empty-actions">
        <button class="btn btn-primary" @click="$emit('start')"><UiIcon name="play"/>开始同步</button>
      </div>
    </div>
  </div>
</section>`,
}
