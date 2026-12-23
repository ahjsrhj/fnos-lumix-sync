// Vue is loaded globally by index.html.
const { computed, ref, watch, nextTick, onMounted } = window.Vue
import UiIcon from '../icons.js'
import { AnimNumber, formatTime, formatClock, formatDuration, formatBytes, formatSpeed, taskLabels } from '../core.js'

const LINE_TAGS = { alert: 'WARN', warn: 'WARN', busy: 'LIVE', ok: 'OK', muted: 'SKIP', info: 'INFO' }

export default {
  name: 'ActivityView',
  components: { UiIcon, AnimNumber },
  props: { task: Object, config: Object, host: Object, syncStarting: Boolean },
  emits: ['cancel', 'open-folder', 'start'],
  setup(props) {
    const running = computed(() => props.task.state === 'running')
    const autoDisconnected = computed(() => props.task.state === 'completed' && Boolean(props.task.autoDisconnected))
    const processed = computed(() => (props.task.completed || 0) + (props.task.skipped || 0))
    const current = computed(() => props.task.current || null)
    const files = computed(() => Array.isArray(props.task.files) ? props.task.files : [])
    const speedText = computed(() => running.value && current.value ? formatSpeed(current.value.speed) : '—')
    const pct = computed(() => {
      if (props.task.state === 'completed') return 100
      if (!props.task.discovered) return 0
      return Math.min(100, Math.round((processed.value / props.task.discovered) * 100))
    })
    const currentPct = computed(() => {
      const file = current.value
      if (!file || !file.size) return 0
      return Math.max(0, Math.min(100, Math.round(((file.transferred || 0) / file.size) * 100)))
    })
    const started = computed(() => !props.task.startedAt || props.task.startedAt.startsWith('0001'))

    const lines = computed(() => {
      if (started.value) return []
      const entries = [{ time: formatClock(props.task.startedAt), tone: 'info', text: `同步任务已启动，目标 ${props.task.discovered} 个文件。` }]

      for (const file of files.value) {
        if (!file || !file.fileName) continue
        const time = formatClock(file.updatedAt)
        if (file.state === 'failed') {
          entries.push({ time, tone: 'alert', text: `【${file.fileName}】同步失败，任务已停止。` })
        } else if (file.state === 'skipped') {
          entries.push({ time, tone: 'muted', text: `【${file.fileName}】已存在，跳过 ${file.index}/${file.total}。` })
        } else {
          entries.push({ time, tone: 'ok', text: `【${file.fileName}】同步成功 ${file.index}/${file.total}。` })
        }
      }

      if (running.value) {
        if (current.value) {
          const file = current.value
          let text = `【${file.fileName}】`
          if (file.state === 'retrying') {
            text += `同步失败，正在重试（第 ${file.attempt}/${file.maxAttempts} 次）`
          } else {
            text += '同步中...'
          }
          text += ` ${file.index}/${file.total}`
          if (file.size > 0) {
            text += ` · ${formatBytes(file.transferred)} / ${formatBytes(file.size)} · ${currentPct.value}%`
          }
          if (file.speed > 0 && file.state !== 'retrying') {
            text += ` · ${formatSpeed(file.speed)}`
          }
          entries.push({ time: formatClock(file.updatedAt), tone: file.state === 'retrying' ? 'warn' : 'busy', text })
        } else {
          entries.push({ time: '', tone: 'busy', text: '正在读取相机图库并准备文件...' })
        }
      } else {
        if (props.task.completed) entries.push({ time: '', tone: 'ok', text: `已完成 ${props.task.completed} 个文件，已写入目标目录。` })
        if (props.task.skipped) entries.push({ time: '', tone: 'muted', text: `跳过 ${props.task.skipped} 个文件（已存在或不在同步范围）。` })
        if (props.task.failed) entries.push({ time: '', tone: 'alert', text: `同步已停止：${props.task.failed} 个文件处理失败，后续文件未继续处理。` })
        if (props.task.lastError) entries.push({ time: '', tone: 'alert', text: props.task.lastError })
        if (autoDisconnected.value) {
          entries.push({ time: '', tone: 'ok', text: '同步完成，已自动断开相机连接，可在设置中调整。' })
        }
        if (props.task.finishedAt) {
          const tone = props.task.state === 'failed' ? 'alert' : props.task.state === 'cancelled' ? 'muted' : 'ok'
          entries.push({ time: formatClock(props.task.finishedAt), tone, text: `任务结束：${taskLabels[props.task.state] || props.task.state}。` })
        }
      }
      return entries
    })

    const scroller = ref(null)
    const stickToBottom = ref(true)
    const onScroll = () => {
      const node = scroller.value
      if (!node) return
      stickToBottom.value = node.scrollHeight - node.scrollTop - node.clientHeight < 48
    }
    const scrollToBottom = async () => {
      if (!stickToBottom.value) return
      await nextTick()
      const node = scroller.value
      if (node) node.scrollTop = node.scrollHeight
    }
    watch(() => props.task.state, (state) => {
      if (state === 'running') stickToBottom.value = true
      scrollToBottom()
    })
    watch(() => [files.value.length, current.value ? current.value.transferred : 0, current.value ? current.value.state : ''], scrollToBottom)
    onMounted(scrollToBottom)

    const tagOf = (tone) => LINE_TAGS[tone] || 'INFO'

    return {
      running, autoDisconnected, processed, current, speedText, pct, currentPct, started, lines,
      scroller, onScroll, tagOf, taskLabels, formatTime, formatDuration, formatClock,
    }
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
    <div class="stat"><span>实时速度</span><strong class="mono stat-speed">{{ speedText }}</strong></div>
    <div class="stat"><span>耗时</span><strong>{{ formatDuration(task.startedAt, running ? '' : task.finishedAt) }}</strong></div>
    <div class="stat"><span>上次完成</span><strong>{{ formatTime(task.finishedAt) }}</strong></div>
  </div>
  <p class="callout ok" v-if="autoDisconnected">
    <UiIcon name="check"/><span>同步完成，已自动断开相机连接，可在设置中调整。</span>
  </p>

  <div class="progress-caption" v-if="!started">
    <span>已处理 <b>{{ processed }}</b> / {{ task.discovered || 0 }} 个文件</span>
    <span class="is-error" v-if="task.failed">失败 {{ task.failed }}</span>
    <span class="progress-current" v-if="running && current">【{{ current.fileName }}】 {{ current.index }}/{{ current.total }}</span>
    <strong class="mono">{{ speedText }}</strong>
  </div>
  <div class="progress" :class="{'is-running': running}" v-if="!started" :style="{'--pct': pct + '%'}"><i></i></div>

  <div class="terminal activity-terminal" v-if="!started">
    <div class="terminal-bar">
      <span class="lights"><i></i><i></i><i></i></span>
      <span class="mono">lumixsync · session</span>
      <span class="spacer"></span>
      <span class="mono">{{ running ? 'LIVE' : 'IDLE' }}</span>
    </div>
    <div class="terminal-scroll" ref="scroller" @scroll="onScroll">
      <div v-for="(l, i) in lines" :key="i" class="log-line" :class="'tone-' + l.tone" :style="{'animation-delay': Math.min(i, 12) * 30 + 'ms'}">
        <span class="log-meta">
          <span class="log-time mono">{{ l.time || '—' }}</span>
          <span class="log-tag mono">{{ tagOf(l.tone) }}</span>
        </span>
        <span class="log-text">{{ l.text }}</span>
      </div>
    </div>
    <footer class="terminal-foot mono">
      <span>LUMIX SYNC · SESSION {{ running ? 'LIVE' : 'IDLE' }}</span>
      <span>{{ running ? '进度与速度实时刷新' : '任务已结束' }}</span>
    </footer>
  </div>

  <div class="card" v-else>
    <div class="empty">
      <span class="empty-ico"><UiIcon name="clock"/></span>
      <strong>还没有同步记录</strong>
      <p>配对相机并选择保存目录后，在总览页点击「开始同步」即可，这里会实时显示进度与结果。</p>
      <div class="empty-actions">
        <button class="btn btn-primary" :class="{'is-busy': syncStarting}" :disabled="syncStarting" @click="$emit('start')">
          <UiIcon :name="syncStarting ? 'refresh' : 'play'"/>{{ syncStarting ? '正在启动…' : '开始同步' }}
        </button>
      </div>
    </div>
  </div>
</section>`,
}
