const { reactive, ref, watch, onBeforeUnmount } = window.Vue

// Shared UI state: current view, open modal and transient toasts.
export const ui = reactive({
  view: 'board',
  modal: null,
  toasts: [],
  refreshing: false,
})

export const shared = ui

let toastSeq = 0

export function pushToast(text, tone = 'info', timeout = 4200) {
  if (!text) return
  const id = ++toastSeq
  ui.toasts.push({ id, text, tone })
  if (ui.toasts.length > 4) ui.toasts.splice(0, ui.toasts.length - 4)
  if (timeout > 0) {
    setTimeout(() => dismissToast(id), timeout)
  }
  return id
}

export function dismissToast(id) {
  const index = ui.toasts.findIndex((item) => item.id === id)
  if (index >= 0) ui.toasts.splice(index, 1)
}

export function formatBytes(bytes) {
  if (bytes === null || bytes === undefined || bytes < 0) return '—'
  if (bytes === 0) return '0 B'
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  if (bytes < 1024 * 1024 * 1024) return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
  return `${(bytes / (1024 * 1024 * 1024)).toFixed(2)} GB`
}

export function formatSpeed(bytesPerSecond) {
  const value = Number(bytesPerSecond) || 0
  if (value <= 0) return '0 B/s'
  return `${formatBytes(value)}/s`
}

export function formatTime(iso) {
  if (!iso || iso.startsWith('0001')) return '—'
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) return '—'
  return date.toLocaleString('zh-CN', { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' })
}

export function formatClock(iso) {
  if (!iso || iso.startsWith('0001')) return '--:--:--'
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) return '--:--:--'
  return date.toLocaleTimeString('zh-CN', { hour12: false })
}

export function formatDuration(fromIso, toIso) {
  if (!fromIso || fromIso.startsWith('0001')) return '—'
  const from = new Date(fromIso).getTime()
  const to = toIso && !toIso.startsWith('0001') ? new Date(toIso).getTime() : Date.now()
  const seconds = Math.max(0, Math.round((to - from) / 1000))
  if (seconds < 60) return `${seconds} 秒`
  const minutes = Math.floor(seconds / 60)
  if (minutes < 60) return `${minutes} 分 ${String(seconds % 60).padStart(2, '0')} 秒`
  return `${Math.floor(minutes / 60)} 小时 ${String(minutes % 60).padStart(2, '0')} 分`
}

export const taskLabels = { idle: '待命', running: '同步中', completed: '已完成', failed: '需要关注', cancelled: '已取消' }

export function pairingTone(pairing) {
  if (!pairing) return 'idle'
  if (pairing.paired) return 'ok'
  if (pairing.state === 'error') return 'error'
  if (['discovering', 'pairing', 'awaiting_confirmation'].includes(pairing.state)) return 'busy'
  return 'idle'
}

export function pairingLabel(pairing) {
  if (!pairing) return '读取中'
  if (pairing.paired) return '已配对'
  if (pairing.state === 'error') return '配对失败'
  if (pairing.state === 'discovering') return '正在发现'
  if (pairing.state === 'pairing') return '正在配对'
  if (pairing.state === 'awaiting_confirmation') return '等待确认'
  return '未配对'
}

// Derives the three-step onboarding state shared by the board and the hero.
export function setupSteps({ config, pairing, task }) {
  const hasTarget = Boolean(config && config.targetDirectory)
  const paired = Boolean(pairing && pairing.paired)
  const synced = Boolean(task && (task.state === 'completed' || task.completed > 0))
  const steps = [
    {
      key: 'target',
      title: '选择保存目录',
      detail: hasTarget ? config.targetDirectory : '指定 NAS 上存放照片和视频的文件夹',
      done: hasTarget,
      action: 'settings',
      cta: hasTarget ? '更换' : '立即选择',
    },
    {
      key: 'pair',
      title: '配对相机',
      detail: paired ? (pairing.camera || '相机已连接') : '相机与 NAS 处于同一局域网后配对',
      done: paired,
      action: 'connection',
      cta: paired ? '查看' : '去配对',
    },
    {
      key: 'sync',
      title: '开始第一次同步',
      detail: synced ? '已完成首次同步，可随时增量补齐' : '把相机中的照片和视频增量备份到 NAS',
      done: synced,
      action: 'sync',
      cta: '开始同步',
    },
  ]
  let current = steps.findIndex((step) => !step.done)
  if (current < 0) current = steps.length - 1
  steps.forEach((step, index) => { step.current = index === current && !step.done })
  return { steps, ready: hasTarget && paired, nextIndex: current }
}

// Tweened number so counters glide instead of jumping while a task progresses.
export const AnimNumber = {
  name: 'AnimNumber',
  props: {
    value: { type: Number, default: 0 },
    duration: { type: Number, default: 520 },
  },
  setup(props) {
    const shown = ref(props.value || 0)
    let frame = 0
    watch(() => props.value, (next, prev) => {
      const from = Number(prev) || 0
      const to = Number(next) || 0
      if (from === to) return
      const reduce = window.matchMedia && window.matchMedia('(prefers-reduced-motion: reduce)').matches
      if (reduce) { shown.value = to; return }
      const start = performance.now()
      cancelAnimationFrame(frame)
      const tick = (now) => {
        const progress = Math.min(1, (now - start) / props.duration)
        const eased = 1 - Math.pow(1 - progress, 3)
        shown.value = Math.round(from + (to - from) * eased)
        if (progress < 1) frame = requestAnimationFrame(tick)
      }
      frame = requestAnimationFrame(tick)
    })
    onBeforeUnmount(() => cancelAnimationFrame(frame))
    return { shown }
  },
  template: `<span class="anim-num">{{ shown }}</span>`,
}
