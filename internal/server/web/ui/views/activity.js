// Vue is loaded globally by index.html.
const { computed } = window.Vue
import UiIcon from '../icons.js'
import { formatTime, formatClock, formatDuration, taskLabels } from '../core.js'

export default {
  name: 'ActivityView',
  components: { UiIcon },
  props: { task: Object, config: Object, host: Object },
  emits: ['cancel', 'open-folder'],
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
      if (started.value) return [{ time: '--:--:--', tone: 'muted', text: '还没有同步记录。配置目标目录并连接相机后，可在总览页开始同步。' }]
      const entries = [{ time: formatClock(props.task.startedAt), tone: 'info', text: '同步任务已启动，目标 ' + props.task.discovered + ' 个文件。' }]
      if (props.task.completed) entries.push({ time: '', tone: 'ok', text: '已完成 ' + props.task.completed + ' 个文件，已写入目标目录。' })
      if (props.task.skipped) entries.push({ time: '', tone: 'muted', text: '跳过 ' + props.task.skipped + ' 个文件（已存在或不在同步范围）。' })
      if (props.task.failed) entries.push({ time: '', tone: 'alert', text: props.task.failed + ' 个文件失败，未覆盖目标目录中的任何文件。' })
      if (props.task.lastError) entries.push({ time: '', tone: 'alert', text: props.task.lastError })
      if (props.task.finishedAt && !running.value) entries.push({ time: formatClock(props.task.finishedAt), tone: 'ok', text: '任务结束：' + (taskLabels[props.task.state] || props.task.state) + '。' })
      if (running.value) entries.push({ time: '', tone: 'busy', text: '正在读取相机图库，进度每 5 秒刷新。' })
      return entries
    })
    return { running, pct, started, lines, taskLabels, formatTime, formatDuration, formatClock }
  },
  template: `
<section class="page">
  <header class="page-head">
    <div class="page-head-copy">
      <span class="kicker">SESSION LOG</span>
      <h2>同步记录</h2>
      <p>仅展示脱敏信息，不包含相机凭据与完整文件路径。</p>
    </div>
    <div class="page-head-actions">
      <button class="ghost" v-if="host && host.connected && config && config.targetDirectory" @click="$emit('open-folder')"><UiIcon name="folder"/>打开保存目录</button>
      <button class="ghost" v-if="running" @click="$emit('cancel')"><UiIcon name="stop"/>取消同步</button>
    </div>
  </header>

  <div class="log-grid">
    <div class="log-summary">
      <div class="log-stat"><span>状态</span><strong :class="'t-' + task.state">{{ taskLabels[task.state] || task.state }}</strong></div>
      <div class="log-stat"><span>进度</span><strong>{{ pct }}%</strong></div>
      <div class="log-stat"><span>开始</span><strong class="mono">{{ formatClock(task.startedAt) }}</strong></div>
      <div class="log-stat"><span>耗时</span><strong>{{ formatDuration(task.startedAt, running ? '' : task.finishedAt) }}</strong></div>
      <div class="log-stat"><span>上次完成</span><strong>{{ formatTime(task.finishedAt) }}</strong></div>
    </div>

    <div class="log-card">
      <div class="log-scroll">
        <div v-for="(l, i) in lines" :key="i" class="log-line" :class="'tone-' + l.tone">
          <span class="log-meta">
            <span class="log-time mono">{{ l.time || '—' }}</span>
            <span class="log-tag mono">{{ l.tone === 'alert' ? 'WARN' : l.tone === 'busy' ? 'LIVE' : l.tone === 'ok' ? 'OK' : 'INFO' }}</span>
          </span>
          <span class="log-text">{{ l.text }}</span>
        </div>
      </div>
      <footer class="log-foot mono">
        <span>LUMIX SYNC · SESSION {{ task.state === 'running' ? 'LIVE' : 'IDLE' }}</span>
        <span>每 5 秒刷新</span>
      </footer>
    </div>
  </div>
</section>`,
}
