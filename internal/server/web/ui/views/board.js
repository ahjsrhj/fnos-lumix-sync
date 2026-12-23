// Vue is loaded globally by index.html.
const { computed } = window.Vue
import UiIcon from '../icons.js'
import { AnimNumber, formatTime, formatClock, formatDuration, formatBytes, formatSpeed, taskLabels, pairingTone, pairingLabel, setupSteps } from '../core.js'

export default {
  name: 'BoardView',
  components: { UiIcon, AnimNumber },
  props: { config: Object, fsContext: Object, host: Object, pairing: Object, task: Object, syncStarting: Boolean },
  emits: ['start-task', 'cancel-task', 'open', 'view', 'edit', 'open-folder'],
  setup(props, { emit }) {
    const running = computed(() => props.task.state === 'running')
    const syncBusy = computed(() => Boolean(props.syncStarting))
    const autoDisconnected = computed(() => props.task.state === 'completed' && Boolean(props.task.autoDisconnected))
    const processed = computed(() => (props.task.completed || 0) + (props.task.skipped || 0))
    const current = computed(() => props.task.current || null)
    const speedText = computed(() => running.value && current.value ? formatSpeed(current.value.speed) : '—')
    const filePercent = computed(() => {
      const file = current.value
      if (!file || !file.size) return 0
      return Math.max(0, Math.min(100, Math.round(((file.transferred || 0) / file.size) * 100)))
    })
    const pct = computed(() => {
      if (props.task.state === 'completed') return 100
      if (!props.task.discovered) return 0
      return Math.min(100, Math.round((processed.value / props.task.discovered) * 100))
    })
    const dial = 2 * Math.PI * 84
    const dialOffset = computed(() => dial * (1 - pct.value / 100))
    const dialTone = computed(() => {
      if (props.task.state === 'running') return 'is-running'
      if (props.task.state === 'completed') return 'is-done'
      if (props.task.state === 'failed') return 'is-error'
      return 'is-idle'
    })

    const setup = computed(() => setupSteps({ config: props.config, pairing: props.pairing, task: props.task }))
    const showSetup = computed(() => !setup.value.steps.every((step) => step.done))

    const counts = computed(() => [
      { key: 'discovered', label: '已发现', value: props.task.discovered || 0, icon: 'image', tone: 'ink' },
      { key: 'completed', label: '已完成', value: props.task.completed || 0, icon: 'check', tone: 'ok' },
      { key: 'skipped', label: '已跳过', value: props.task.skipped || 0, icon: 'skip', tone: 'muted' },
      { key: 'failed', label: '失败', value: props.task.failed || 0, icon: 'alert', tone: 'alert' },
    ])

    const targetDisplay = computed(() => {
      if (props.fsContext && props.fsContext.target && props.fsContext.target.displayPath) {
        return props.fsContext.target.displayPath
      }
      return props.config.targetDirectory || '未设置'
    })

    const recent = computed(() => {
      const finished = props.task.discovered > 0 || props.task.state !== 'idle'
      return [
        {
          key: 'sync',
          icon: 'download',
          tone: props.task.state === 'failed' ? 'alert' : (finished ? 'ok' : 'muted'),
          title: '本次同步',
          detail: finished
            ? `完成 ${props.task.completed} 个文件 · 跳过 ${props.task.skipped} 个文件${props.task.failed ? ` · 失败 ${props.task.failed} 个文件` : ''}`
            : '尚未运行同步任务',
          time: formatTime(props.task.finishedAt),
        },
        {
          key: 'pairing',
          icon: 'connect',
          tone: pairingTone(props.pairing) === 'ok' ? 'ok' : 'muted',
          title: '相机配对',
          detail: props.pairing.camera ? `${props.pairing.camera} · ${pairingLabel(props.pairing)}` : pairingLabel(props.pairing),
          time: '—',
        },
        {
          key: 'target',
          icon: 'folder',
          tone: props.config.targetDirectory ? 'info' : 'muted',
          title: '保存目录',
          detail: targetDisplay.value,
          time: props.config.targetDirectory ? '已设置' : '未设置',
        },
      ]
    })

    const facts = computed(() => [
      { label: '相机', value: props.pairing.camera || '未识别' },
      { label: '保存目录', value: targetDisplay.value },
      { label: '同步内容', value: props.config.syncType === 'photos-and-raw' ? '照片、视频 + RAW' : '照片与视频' },
      { label: '并发路数', value: `${props.config.concurrency} 路` },
      { label: '持续监测', value: props.pairing.connected ? '在线（心跳保活）' : (props.pairing.paired ? '已断开' : '未连接') },
      { label: '相机地址', value: props.config.cameraAddress || '自动发现' },
    ])

    const headline = computed(() => {
      if (running.value) return `正在传输 ${pct.value}%`
      if (props.task.state === 'failed') return '同步需要关注'
      if (props.task.state === 'completed') return '照片与视频已安全落盘'
      if (!props.config.targetDirectory) return '先选择保存目录'
      if (!props.pairing.paired) return '连接相机，开始备份'
      return '一切就绪，随时同步'
    })

    const subline = computed(() => {
      if (running.value) return `正在从相机读取照片和视频写入目标目录，已处理 <b>${processed.value}</b> / ${props.task.discovered || 0} 个文件。单个文件失败会先重试，仍失败则停止同步。`
      if (props.task.state === 'failed') return props.task.lastError || '同步已停止，已完成的文件会保留，可查看同步记录定位原因。'
      if (!props.config.targetDirectory) return '指定 NAS 上存放照片和视频的文件夹后，即可与相机建立连接并开始备份。'
      if (!props.pairing.paired) return '确保相机与 NAS 处于同一局域网，在相机上打开「应用连接」后完成一次配对。'
      return '相机只读同步、不覆盖已有文件；浏览或同步时自动切换相机到回放模式。'
    })

    const onStep = (step) => {
      if (step.action === 'settings') emit('edit')
      else if (step.action === 'connection') emit('view', 'connection')
      else emit('start-task')
    }

    return {
      running, syncBusy, autoDisconnected, processed, current, speedText, filePercent, pct, dial, dialOffset, dialTone, counts, recent, facts, setup, showSetup,
      headline, subline, taskLabels, pairingLabel, pairingTone, targetDisplay,
      formatBytes, formatClock, formatDuration, formatTime, onStep,
    }
  },
  template: `
<section class="board">
  <div class="hero">
    <div class="hero-inner">
      <div class="hero-copy">
        <div class="hero-eyebrow">
          <span class="tag"><UiIcon name="sparkle"/>LUMIX · 无线同步</span>
          <span class="badge" :class="running ? 'badge-warn' : task.state === 'completed' ? 'badge-ok' : task.state === 'failed' ? 'badge-alert' : 'badge-muted'">
            {{ taskLabels[task.state] || task.state }}
          </span>
        </div>

        <h1>{{ headline }}</h1>
        <p v-html="subline"></p>

        <div class="hero-status">
          <i class="dot" :class="pairingTone(pairing) === 'ok' ? 'ok' : pairingTone(pairing) === 'busy' ? 'busy' : pairingTone(pairing) === 'error' ? 'off' : ''"></i>
          <span class="txt">{{ pairing.paired ? (pairing.camera || '相机') + ' · 已配对' : pairingLabel(pairing) }}</span>
          <button class="link" @click="$emit('open', 'help-connect')">如何连接<UiIcon name="chevron"/></button>
        </div>

        <div class="progress" :class="{'is-running': running}" v-if="running || task.discovered" :style="{'--pct': pct + '%'}"><i></i></div>
        <p class="callout ok auto-disconnect-note" v-if="autoDisconnected">
          <UiIcon name="check"/><span>同步完成，已自动断开相机连接，可在设置中调整。</span>
        </p>

        <div class="transfer-live" v-if="running && current">
          <span class="transfer-file" :title="current.fileName">【{{ current.fileName }}】</span>
          <span class="transfer-state">{{ current.state === 'retrying' ? '重试中' : '同步中' }}</span>
          <span class="transfer-count mono">{{ current.index }}/{{ current.total }}</span>
          <span class="transfer-track"><i :style="{width: filePercent + '%'}"></i></span>
          <span class="transfer-bytes mono">{{ formatBytes(current.transferred) }} / {{ formatBytes(current.size) }}</span>
          <strong class="transfer-speed mono">{{ speedText }}</strong>
        </div>
        <div class="transfer-live is-preparing" v-else-if="running">
          <span class="transfer-state">{{ task.phase || '正在读取相机图库并准备文件…' }}</span>
        </div>

        <div class="hero-actions">
          <button v-if="!running" class="btn btn-primary btn-lg" :class="{'is-busy': syncBusy}" :disabled="syncBusy" @click="$emit('start-task')">
            <UiIcon :name="syncBusy ? 'refresh' : 'play'"/>{{ syncBusy ? '正在启动…' : (task.state === 'completed' ? '再次同步' : '开始同步') }}
          </button>
          <button v-else class="btn btn-danger-ghost btn-lg" @click="$emit('cancel-task')">
            <UiIcon name="stop"/>取消同步
          </button>
          <button class="btn btn-ghost" @click="$emit('view', 'gallery')"><UiIcon name="image"/>浏览媒体</button>
          <button class="btn btn-ghost" v-if="host && host.connected && config.targetDirectory" @click="$emit('open-folder')"><UiIcon name="folder"/>打开目录</button>
        </div>
      </div>

      <div class="dial" :class="dialTone">
        <svg viewBox="0 0 200 200" aria-hidden="true">
          <circle class="track" cx="100" cy="100" r="84"/>
          <circle class="value" cx="100" cy="100" r="84" :stroke-dasharray="dial" :stroke-dashoffset="dialOffset"/>
        </svg>
        <div class="dial-center">
          <strong><AnimNumber :value="pct"/><small>%</small></strong>
          <span>{{ taskLabels[task.state] || task.state }}</span>
          <em>{{ processed }}/{{ task.discovered || 0 }}</em>
        </div>
      </div>
    </div>
  </div>

  <div class="steps-grid" v-if="showSetup">
    <button
      v-for="(step, idx) in setup.steps"
      :key="step.key"
      class="step-card"
      :class="{done: step.done, current: step.current}"
      :disabled="step.action === 'sync' && syncBusy"
      @click="onStep(step)"
    >
      <div class="step-top">
        <span class="step-num"><UiIcon v-if="step.done" name="check"/><template v-else>{{ idx + 1 }}</template></span>
        <strong>{{ step.title }}</strong>
      </div>
      <small>{{ step.detail }}</small>
      <span class="step-cta">{{ step.cta }}<UiIcon name="arrowRight"/></span>
    </button>
  </div>

  <div class="metrics">
    <button v-for="c in counts" :key="c.key" class="metric" :class="'tone-' + c.tone" @click="$emit('view', 'activity')">
      <span class="metric-ico"><UiIcon :name="c.icon"/></span>
      <span class="metric-body"><span>{{ c.label }}</span><strong><AnimNumber :value="c.value"/></strong></span>
    </button>
  </div>

  <div class="board-lower">
    <section class="card">
      <header class="card-head">
        <div><h3>最近动态</h3><p>同步与连接的关键节点</p></div>
        <button class="link" @click="$emit('view', 'activity')">全部记录<UiIcon name="chevron"/></button>
      </header>
      <div class="card-body">
        <ul class="activity-list">
          <li v-for="r in recent" :key="r.key">
            <span class="activity-ico" :class="'tone-' + r.tone"><UiIcon :name="r.icon"/></span>
            <div><strong>{{ r.title }}</strong><small :title="r.detail">{{ r.detail }}</small></div>
            <time>{{ r.time }}</time>
          </li>
        </ul>
      </div>
    </section>

    <section class="card">
      <header class="card-head">
        <div><h3>同步配置</h3><p>当前生效的设置</p></div>
        <button class="link" @click="$emit('edit')">修改<UiIcon name="chevron"/></button>
      </header>
      <div class="card-body">
        <dl class="facts">
          <div v-for="f in facts" :key="f.label"><dt>{{ f.label }}</dt><dd :title="f.value">{{ f.value }}</dd></div>
        </dl>
      </div>
    </section>
  </div>
</section>`,
}
