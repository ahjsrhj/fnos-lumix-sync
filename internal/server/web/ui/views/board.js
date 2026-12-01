// Vue is loaded globally by index.html.
const { computed } = window.Vue
import UiIcon from '../icons.js'
import { formatTime, formatClock, formatDuration, taskLabels, pairingTone, pairingLabel } from '../core.js'

export default {
  name: 'BoardView',
  components: { UiIcon },
  props: { config: Object, fsContext: Object, host: Object, pairing: Object, task: Object },
  emits: ['start-task', 'cancel-task', 'open', 'view', 'edit', 'open-folder'],
  setup(props) {
    const running = computed(() => props.task.state === 'running')
    const done = computed(() => (props.task.completed || 0) + (props.task.skipped || 0) + (props.task.failed || 0))
    const pct = computed(() => {
      if (props.task.state === 'completed') return 100
      if (!props.task.discovered) return 0
      return Math.min(100, Math.round((done.value / props.task.discovered) * 100))
    })
    const dial = 2 * Math.PI * 78
    const dialOffset = computed(() => dial * (1 - pct.value / 100))
    const counts = computed(() => [
      { key: 'discovered', label: '已发现', value: props.task.discovered, icon: 'image', tone: 'ink' },
      { key: 'completed', label: '已完成', value: props.task.completed, icon: 'check', tone: 'ok' },
      { key: 'skipped', label: '已跳过', value: props.task.skipped, icon: 'skip', tone: 'muted' },
      { key: 'failed', label: '失败', value: props.task.failed, icon: 'alert', tone: 'alert' },
    ])
    const recent = computed(() => {
      const finished = props.task.discovered > 0 || props.task.state !== 'idle'
      return [
        { key: 'completed', icon: 'check', tone: 'ok', title: '本次同步', detail: finished ? '完成 ' + props.task.completed + ' 张，跳过 ' + props.task.skipped + ' 张' : '尚未运行同步任务', time: formatTime(props.task.finishedAt) },
        { key: 'pairing', icon: 'connect', tone: pairingTone(props.pairing) === 'ok' ? 'ok' : 'muted', title: '相机配对', detail: props.pairing.camera ? props.pairing.camera + ' · ' + pairingLabel(props.pairing) : pairingLabel(props.pairing), time: formatTime(props.task.startedAt) },
        { key: 'camera-on', icon: 'camera', tone: 'info', title: '相机已连接', detail: props.pairing.paired ? '相机已接受配对并返回会话' : '等待相机接入', time: '—' },
      ]
    })
    const targetDisplay = computed(() => {
      if (props.fsContext && props.fsContext.target && props.fsContext.target.displayPath) {
        return props.fsContext.target.displayPath
      }
      return props.config.targetDirectory || '未设置'
    })
    const facts = computed(() => [
      { label: '相机', value: props.pairing.camera || '未识别' },
      { label: '保存目录', value: targetDisplay.value },
      { label: '同步内容', value: props.config.syncType === 'photos-and-raw' ? 'JPEG + RAW' : 'JPEG' },
      { label: '并发', value: props.config.concurrency + ' 路' },
      { label: '持续监测', value: props.pairing.connected ? '在线（定时保活）' : (props.pairing.paired ? '已断开' : '未连接') },
    ])
    return { running, pct, dial, dialOffset, counts, recent, facts, taskLabels, pairingLabel, pairingTone, formatClock, formatDuration, formatTime }
  },
  template: `
<section class="board">
  <div class="hero">
    <div class="hero-head">
      <span class="hero-label"><UiIcon name="star"/>LUMIX S9 · 无线同步</span>
      <span class="hero-head-meta">
        <span v-if="task.state === 'running'">开始 {{ formatClock(task.startedAt) }} · 已同步 {{ task.completed }} 张</span>
        <span v-else-if="task.state === 'completed'">上次完成 {{ formatTime(task.finishedAt) }} · 耗时 {{ formatDuration(task.startedAt, task.finishedAt) }}</span>
        <span v-else>开始 {{ formatClock(task.startedAt) }} · 耗时 {{ formatDuration(task.startedAt, '') }}</span>
      </span>
      <span class="hero-badge" :class="'is-' + task.state">{{ taskLabels[task.state] || task.state }}</span>
    </div>

    <div class="hero-main">
      <div class="hero-camera" aria-hidden="true">
        <div class="cam-body">
          <span class="cam-grip"></span>
          <span class="cam-hump"></span>
          <div class="cam-lens"><span class="lens-ring"></span><i class="lens-1"></i><i class="lens-2"></i><i class="lens-glint"></i></div>
          <span class="cam-dial"></span>
          <span class="cam-grip-text">S9</span>
          <span class="cam-badge">LUMIX</span>
        </div>
      </div>

      <div class="hero-copy">
        <template v-if="task.state === 'running'">
          <span class="kicker">正在同步</span>
          <h1>正在传输 {{ pct }}%</h1>
          <p>正在从相机读取照片写入目标目录，已处理 <b>{{ task.completed }}</b> / {{ task.discovered }} 个文件。</p>
        </template>
        <template v-else>
          <span class="kicker">相机照片备份</span>
          <h1>把每一张交还给 NAS。</h1>
          <p>相机只读同步、不覆盖已有文件；同步或浏览照片时自动切换至回放模式。</p>
        </template>
        <div class="hero-connect" :class="'tone-' + pairingTone(pairing)">
          <span class="pulse"><i/></span>
          <span class="hero-connect-text">{{ pairing.paired ? (pairing.camera || '相机') + ' · 已配对' : pairingLabel(pairing) }}</span>
          <button class="link" @click="$emit('open', 'help-connect')">如何连接</button>
        </div>
      </div>

      <div class="hero-dial">
        <svg viewBox="0 0 200 200" aria-hidden="true">
          <circle class="dial-track" cx="100" cy="100" r="78"/>
          <circle class="dial-value" cx="100" cy="100" r="78" :stroke-dasharray="dial" :stroke-dashoffset="dialOffset"/>
        </svg>
        <div class="dial-center">
          <strong>{{ pct }}<small>%</small></strong>
          <span>{{ taskLabels[task.state] || task.state }}</span>
          <em>{{ task.completed }}/{{ task.discovered || 0 }}</em>
        </div>
        <span class="orbit-dot" aria-hidden="true"/>
      </div>
    </div>

    <div class="hero-foot">
      <div class="hero-timing">
        <span>开始 {{ formatClock(task.startedAt) }}</span>
        <span class="sep">·</span>
        <span>耗时 {{ formatDuration(task.startedAt, task.state === 'running' ? '' : task.finishedAt) }}</span>
        <span class="sep">·</span>
        <span v-if="task.state === 'running'">已同步 {{ task.completed }} 张</span>
        <span v-else-if="task.state === 'completed'">上次完成 {{ formatTime(task.finishedAt) }}</span>
        <span v-else>等待第一次同步</span>
      </div>
      <div class="hero-actions">
        <button class="on-dark" v-if="task.state !== 'running'" @click="$emit('start-task')"><UiIcon name="play"/>开始同步</button>
        <button class="on-dark danger" v-else @click="$emit('cancel-task')"><UiIcon name="stop"/>取消同步</button>
        <button class="on-dark ghost" @click="$emit('view', 'gallery')"><UiIcon name="image"/>浏览照片</button>
        <button class="on-dark ghost" v-if="host && host.connected && config.targetDirectory" @click="$emit('open-folder')"><UiIcon name="folder"/>打开目录</button>
        <button class="on-dark ghost" @click="$emit('edit')"><UiIcon name="settings"/>设置</button>
      </div>
    </div>
  </div>

  <div class="metrics">
    <article v-for="c in counts" :key="c.key" class="metric" :class="'tone-' + c.tone" @click="$emit('view', 'activity')" role="button" tabindex="0" @keydown.enter="$emit('view', 'activity')">
      <span class="metric-icon"><UiIcon :name="c.icon"/></span>
      <div><span>{{ c.label }}</span><strong>{{ c.value }}</strong></div>
    </article>
  </div>

  <div class="lower">
    <section class="panel">
      <header class="panel-head">
        <span class="panel-title"><b>01</b>最近同步</span>
        <button class="link" @click="$emit('view', 'activity')">全部记录</button>
      </header>
      <ul class="recent">
        <li v-for="r in recent" :key="r.key">
          <span class="dot" :class="'tone-' + r.tone"><UiIcon :name="r.icon"/></span>
          <div><strong>{{ r.title }}</strong><small>{{ r.detail }}</small></div>
          <time>{{ r.time }}</time>
        </li>
      </ul>
    </section>

    <section class="panel aside">
      <header class="panel-head">
        <span class="panel-title"><b>02</b>相机状态</span>
        <button class="ghost mini" @click="$emit('view', 'connection')">详情<UiIcon name="chevron"/></button>
      </header>
      <dl class="facts">
        <div v-for="f in facts" :key="f.label"><dt>{{ f.label }}</dt><dd>{{ f.value }}</dd></div>
      </dl>
    </section>
  </div>
</section>`,
}
