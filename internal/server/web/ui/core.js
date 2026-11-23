const { reactive } = window.Vue

// Shared UI state: current view and open modal. Reactive so every view follows tab switches.
export const ui = reactive({
  view: 'board',
  modal: null,
})

export const shared = ui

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
