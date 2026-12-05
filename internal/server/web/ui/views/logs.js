// Vue is loaded globally by index.html.
const { ref, computed, onMounted, onBeforeUnmount, nextTick } = window.Vue
import UiIcon from '../icons.js'
import { pushToast } from '../core.js'

const MAX_ENTRIES = 4000
const PAGE_SIZE = 20
const LEVELS = [
  { key: '', label: '全部' },
  { key: 'debug', label: '调试' },
  { key: 'info', label: '信息' },
  { key: 'warn', label: '警告' },
  { key: 'error', label: '错误' },
]
const SCOPES = [
  { key: '', label: '全部来源' },
  { key: 'pairing', label: '配对' },
  { key: 'discovery', label: '发现/探测' },
  { key: 'cam.cgi', label: '相机控制' },
  { key: 'diagnostics', label: '连接诊断' },
  { key: 'monitor', label: '心跳' },
  { key: 'dlna', label: '图库 DLNA' },
  { key: 'media', label: '媒体下载' },
  { key: 'sync', label: '同步' },
  { key: 'gallery', label: '照片浏览' },
  { key: 'config', label: '配置' },
  { key: 'system', label: '系统' },
]
const LEVEL_RANK = { debug: 0, info: 1, warn: 2, error: 3 }
const LEVEL_TAG = { debug: 'DEBUG', info: 'INFO', warn: 'WARN', error: 'ERROR' }
const LEVEL_TONE = { debug: 'muted', info: 'info', warn: 'warn', error: 'alert' }

function clockOf(iso) {
  if (!iso) return '--:--:--'
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) return '--:--:--'
  const pad = (value, size = 2) => String(value).padStart(size, '0')
  return `${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}.${pad(date.getMilliseconds(), 3)}`
}

// Precompute the searchable text and field list once per entry so filtering and
// rendering never re-walk the fields map on every keystroke or incoming frame.
function prepareEntry(entry) {
  const fields = entry.fields ? Object.entries(entry.fields) : []
  const fieldText = fields.length ? fields.map(([key, value]) => `${key}=${value}`).join(' ') : ''
  entry._fields = fields
  entry._search = `${entry.message || ''} ${entry.scope || ''} ${fieldText}`.toLowerCase()
  return entry
}

export default {
  name: 'LogsView',
  components: { UiIcon },
  props: {
    loadLogs: { type: Function, required: true },
    streamUrl: { type: Function, required: true },
    clearLogs: { type: Function, required: true },
    runConnectionTest: { type: Function, required: true },
  },
  setup(props) {
    const entries = ref([])
    const level = ref('')
    const scope = ref('')
    const keyword = ref('')
    const streaming = ref(false)
    const autoScroll = ref(true)
    const expanded = ref({})
    const testing = ref(false)
    const testResult = ref(null)
    const loadError = ref('')
    const scroller = ref(null)
    const lastSeq = ref(0)
    const hasOlder = ref(false)
    const loadingOlder = ref(false)
    const knownSeq = new Set()
    let source = null
    let pollTimer = 0
    let generation = 0

    const filtered = computed(() => {
      const min = level.value ? (LEVEL_RANK[level.value] ?? 1) : -1
      const needle = keyword.value.trim().toLowerCase()
      const matched = []
      for (const entry of entries.value) {
        if (min >= 0 && (LEVEL_RANK[entry.level] ?? 1) < min) continue
        if (scope.value && String(entry.scope || '').toLowerCase() !== scope.value) continue
        if (needle && !entry._search.includes(needle)) continue
        matched.push(entry)
      }
      return matched
    })

    const matchedCount = computed(() => {
      const min = level.value ? (LEVEL_RANK[level.value] ?? 1) : -1
      const needle = keyword.value.trim().toLowerCase()
      let total = 0
      for (const entry of entries.value) {
        if (min >= 0 && (LEVEL_RANK[entry.level] ?? 1) < min) continue
        if (scope.value && String(entry.scope || '').toLowerCase() !== scope.value) continue
        if (needle && !entry._search.includes(needle)) continue
        total++
      }
      return total
    })

    const counts = computed(() => {
      const tally = { total: entries.value.length, error: 0, warn: 0, info: 0, debug: 0 }
      for (const entry of entries.value) tally[entry.level] = (tally[entry.level] || 0) + 1
      return tally
    })
    const scrollToBottom = async () => {
      await nextTick()
      const node = scroller.value
      if (node) node.scrollTop = node.scrollHeight
    }

    const append = (incoming) => {
      if (!incoming) return
      const list = Array.isArray(incoming) ? incoming : [incoming]
      let changed = false
      for (const entry of list) {
        if (!entry || knownSeq.has(entry.seq)) continue
        knownSeq.add(entry.seq)
        entries.value.push(prepareEntry(entry))
        lastSeq.value = Math.max(lastSeq.value, entry.seq || 0)
        changed = true
      }
      if (!changed) return
      if (entries.value.length > MAX_ENTRIES) {
        const dropped = entries.value.splice(0, entries.value.length - MAX_ENTRIES)
        for (const entry of dropped) knownSeq.delete(entry.seq)
        hasOlder.value = false
      }
      if (autoScroll.value) scrollToBottom()
    }

    const fetchLatest = async () => {
      const requestGeneration = generation
      try {
        const data = await props.loadLogs({ limit: PAGE_SIZE })
        if (requestGeneration !== generation) return
        append(data && data.entries)
        hasOlder.value = Boolean(data && data.hasMore)
        loadError.value = ''
      } catch (err) {
        if (requestGeneration !== generation) return
        loadError.value = err && err.message ? err.message : '读取日志失败'
      }
    }

    const fetchSnapshot = async () => {
      const requestGeneration = generation
      try {
        const data = await props.loadLogs({ after: lastSeq.value, limit: 500 })
        if (requestGeneration !== generation) return
        append(data && data.entries)
        loadError.value = ''
      } catch (err) {
        if (requestGeneration !== generation) return
        loadError.value = err && err.message ? err.message : '读取日志失败'
      }
    }

    const loadOlder = async () => {
      if (loadingOlder.value || !hasOlder.value || !entries.value.length) return
      const oldestSeq = entries.value[0].seq
      if (!oldestSeq) {
        hasOlder.value = false
        return
      }
      const requestGeneration = generation
      loadingOlder.value = true
      try {
        const data = await props.loadLogs({ before: oldestSeq, limit: PAGE_SIZE })
        if (requestGeneration !== generation) return
        const fresh = []
        for (const entry of (data && data.entries) || []) {
          if (!entry || knownSeq.has(entry.seq)) continue
          knownSeq.add(entry.seq)
          fresh.push(prepareEntry(entry))
        }
        if (!fresh.length) {
          hasOlder.value = false
          return
        }
        const node = scroller.value
        const previousHeight = node ? node.scrollHeight : 0
        const previousTop = node ? node.scrollTop : 0
        entries.value = fresh.concat(entries.value)
        hasOlder.value = Boolean(data && data.hasMore)
        loadError.value = ''
        await nextTick()
        if (node) node.scrollTop = node.scrollHeight - (previousHeight - previousTop)
      } catch (err) {
        if (requestGeneration !== generation) return
        loadError.value = err && err.message ? err.message : '加载更早日志失败'
      } finally {
        if (requestGeneration === generation) loadingOlder.value = false
      }
    }

    const onScroll = () => {
      const node = scroller.value
      if (!node) return
      if (autoScroll.value && node.scrollHeight - node.scrollTop - node.clientHeight > 32) {
        autoScroll.value = false
      }
      if (node.scrollTop <= 48) loadOlder()
    }

    const startStream = () => {
      stopStream()
      try {
        source = new EventSource(props.streamUrl(lastSeq.value))
        source.onopen = () => { streaming.value = true; loadError.value = '' }
        source.onmessage = (event) => {
          try { append(JSON.parse(event.data)) } catch (error) { /* ignore malformed frame */ }
        }
        source.onerror = () => {
          streaming.value = false
          if (source) { source.close(); source = null }
          // Fall back to polling; the gateway may not forward server-sent events.
          if (!pollTimer) pollTimer = setInterval(fetchSnapshot, 2000)
        }
      } catch (error) {
        streaming.value = false
        if (!pollTimer) pollTimer = setInterval(fetchSnapshot, 2000)
      }
    }

    const stopStream = () => {
      if (source) { source.close(); source = null }
      if (pollTimer) { clearInterval(pollTimer); pollTimer = 0 }
      streaming.value = false
    }

    const reload = async () => {
      stopStream()
      generation++
      entries.value = []
      knownSeq.clear()
      lastSeq.value = 0
      hasOlder.value = false
      loadingOlder.value = false
      expanded.value = {}
      await fetchLatest()
      startStream()
    }

    const clear = async () => {
      try {
        await props.clearLogs()
        generation++
        entries.value = []
        knownSeq.clear()
        lastSeq.value = 0
        hasOlder.value = false
        loadingOlder.value = false
        expanded.value = {}
        testResult.value = null
        pushToast('日志已清空', 'ok')
        await fetchLatest()
      } catch (err) {
        pushToast('清空日志失败', 'alert')
      }
    }

    const runTest = async () => {
      if (testing.value) return
      testing.value = true
      testResult.value = null
      try {
        const result = await props.runConnectionTest()
        testResult.value = result
        pushToast(result && result.ok ? '连接诊断通过' : '连接诊断发现问题', result && result.ok ? 'ok' : 'warn')
      } catch (err) {
        pushToast('连接诊断执行失败：' + (err && err.message ? err.message : '未知错误'), 'alert')
      } finally {
        testing.value = false
        await fetchSnapshot()
      }
    }

    const renderLine = (entry) => {
      const fields = entry._fields && entry._fields.length
        ? ' ' + entry._fields.map(([key, value]) => `${key}=${value}`).join(' ')
        : ''
      return `${clockOf(entry.time)} [${String(entry.level || '').toUpperCase()}] [${entry.scope || '-'}] ${entry.message}${fields}`
    }

    // Copy and download cover every matching entry currently loaded in the paged view.
    const matchingEntries = () => {
      const min = level.value ? (LEVEL_RANK[level.value] ?? 1) : -1
      const needle = keyword.value.trim().toLowerCase()
      return entries.value.filter((entry) => {
        if (min >= 0 && (LEVEL_RANK[entry.level] ?? 1) < min) return false
        if (scope.value && String(entry.scope || '').toLowerCase() !== scope.value) return false
        return !needle || entry._search.includes(needle)
      })
    }

    const copyAll = async () => {
      const matched = matchingEntries()
      const text = matched.map(renderLine).join('\n')
      try {
        await navigator.clipboard.writeText(text)
        pushToast(`已复制 ${matched.length} 行日志`, 'ok')
      } catch (err) {
        pushToast('复制失败，请手动选择文本', 'warn')
      }
    }

    const download = () => {
      const text = matchingEntries().map(renderLine).join('\n')
      const blob = new Blob([text], { type: 'text/plain;charset=utf-8' })
      const url = URL.createObjectURL(blob)
      const link = document.createElement('a')
      link.href = url
      link.download = `lumixsync-log-${new Date().toISOString().replace(/[:.]/g, '-')}.txt`
      document.body.appendChild(link)
      link.click()
      link.remove()
      URL.revokeObjectURL(url)
    }

    const toggle = (seq) => { expanded.value = { ...expanded.value, [seq]: !expanded.value[seq] } }
    const fieldEntries = (entry) => entry._fields || []

    onMounted(async () => {
      await fetchLatest()
      startStream()
    })
    onBeforeUnmount(stopStream)

    return {
      entries, filtered, counts, matchedCount, level, scope, keyword, streaming, autoScroll, expanded, testing, testResult, loadError,
      scroller, hasOlder, loadingOlder, LEVELS, SCOPES, LEVEL_TAG, LEVEL_TONE, MAX_ENTRIES, PAGE_SIZE,
      clockOf, fieldEntries, toggle, reload, clear, runTest, copyAll, download, fetchSnapshot, loadOlder, onScroll,
    }
  },
  template: `
<section class="page logs-page">
  <header class="page-head">
    <div class="page-head-copy">
      <h2>详细日志</h2>
      <p>记录相机发现、探测、配对、心跳与 HTTP 交互的每一步；凭据与配对载荷已自动脱敏。</p>
    </div>
    <div class="page-head-actions">
      <span class="badge" :class="streaming ? 'badge-ok' : 'badge-muted'">
        <i class="dot" :class="streaming ? 'ok' : ''"></i>{{ streaming ? '实时推送中' : '轮询刷新' }}
      </span>
      <button class="btn btn-primary btn-sm" :disabled="testing" @click="runTest">
        <UiIcon name="bolt"/>{{ testing ? '诊断中…' : '运行连接诊断' }}
      </button>
      <button class="btn btn-ghost btn-sm" @click="reload"><UiIcon name="refresh"/>重新载入</button>
      <button class="btn btn-ghost btn-sm" @click="copyAll"><UiIcon name="card"/>复制</button>
      <button class="btn btn-ghost btn-sm" @click="download"><UiIcon name="download"/>下载</button>
      <button class="btn btn-danger-ghost btn-sm" @click="clear"><UiIcon name="trash"/>清空</button>
    </div>
  </header>

  <div class="log-summary">
    <div class="stat"><span>总条目</span><strong>{{ counts.total }}</strong></div>
    <div class="stat"><span>错误</span><strong class="t-failed">{{ counts.error || 0 }}</strong></div>
    <div class="stat"><span>警告</span><strong class="t-warn">{{ counts.warn || 0 }}</strong></div>
    <div class="stat"><span>信息</span><strong>{{ counts.info || 0 }}</strong></div>
    <div class="stat"><span>调试</span><strong class="t-muted">{{ counts.debug || 0 }}</strong></div>
  </div>

  <div class="card log-test" v-if="testResult">
    <header class="card-head">
      <div><h3>连接诊断结果</h3><p>{{ testResult.summary }}</p></div>
      <span class="badge" :class="testResult.ok ? 'badge-ok' : 'badge-alert'">{{ testResult.ok ? '全部通过' : '存在失败' }}</span>
    </header>
    <div class="card-body">
      <ul class="test-steps">
        <li v-for="(step, index) in testResult.steps" :key="index" :class="step.ok ? 'ok' : 'bad'">
          <UiIcon :name="step.ok ? 'check' : 'alert'"/>
          <div>
            <strong>{{ step.name }}</strong>
            <small>{{ step.detail }}</small>
          </div>
          <span class="mono">{{ step.elapsed }}</span>
        </li>
      </ul>
    </div>
  </div>

  <div class="log-toolbar">
    <div class="seg" role="group" aria-label="日志级别">
      <button v-for="item in LEVELS" :key="item.key" :class="{active: level === item.key}" @click="level = item.key">{{ item.label }}</button>
    </div>
    <select class="log-select" v-model="scope" aria-label="来源过滤">
      <option v-for="item in SCOPES" :key="item.key" :value="item.key">{{ item.label }}</option>
    </select>
    <input class="log-search" type="search" v-model="keyword" placeholder="搜索关键字，如 timeout / refused / HTTP 403" aria-label="搜索日志">
    <label class="log-check"><input type="checkbox" v-model="autoScroll">自动滚动</label>
    <span class="log-count mono">{{ matchedCount }} / {{ entries.length }}</span>
  </div>

  <p class="notice tone-alert" v-if="loadError"><UiIcon name="alert"/><span>{{ loadError }}</span></p>

  <div class="terminal log-terminal">
    <div class="terminal-bar">
      <span class="lights"><i></i><i></i><i></i></span>
      <span class="mono">lumixsync · diagnostics</span>
      <span class="spacer"></span>
      <span class="mono">{{ streaming ? 'LIVE' : 'POLL' }}</span>
    </div>
    <div class="terminal-scroll" ref="scroller" @scroll="onScroll">
      <div class="log-history" v-if="entries.length">
        <button v-if="hasOlder" class="log-load-more" :disabled="loadingOlder" @click="loadOlder">
          {{ loadingOlder ? '正在加载更早日志…' : '上翻或点击加载更早的 ' + PAGE_SIZE + ' 条' }}
        </button>
        <span v-else class="log-history-end">已加载全部日志</span>
      </div>
      <div v-if="!filtered.length" class="log-empty">
        <strong>{{ entries.length ? '没有匹配的日志' : '暂无日志' }}</strong>
        <p>{{ entries.length ? '调整级别、来源或关键字，或加载更早的日志继续查找。' : '点击「运行连接诊断」或前往「相机连接」启动配对，这里会实时显示每一步的详细过程。' }}</p>
      </div>
      <div
        v-for="entry in filtered"
        :key="entry.seq"
        class="log-line log-entry"
        :class="'tone-' + (LEVEL_TONE[entry.level] || 'info')"
        @click="toggle(entry.seq)"
      >
        <span class="log-meta">
          <span class="log-time mono">{{ clockOf(entry.time) }}</span>
          <span class="log-tag mono" :class="'lv-' + entry.level">{{ LEVEL_TAG[entry.level] || 'INFO' }}</span>
          <span class="log-scope mono">{{ entry.scope || '—' }}</span>
        </span>
        <span class="log-text">
          {{ entry.message }}
          <span class="log-fields" v-if="fieldEntries(entry).length">
            <span v-for="[key, value] in fieldEntries(entry)" :key="key" class="log-field mono">
              <b>{{ key }}</b><i>{{ value }}</i>
            </span>
          </span>
          <span class="log-more" v-if="fieldEntries(entry).length">{{ expanded[entry.seq] ? '收起' : '展开详情' }}</span>
        </span>
      </div>
    </div>
    <footer class="terminal-foot mono">
      <span>LUMIX SYNC · DIAGNOSTICS · 每页 {{ PAGE_SIZE }} 条，最多保留 {{ MAX_ENTRIES }} 条</span>
      <span>{{ streaming ? 'SSE 实时推送' : '每 2 秒轮询' }}</span>
    </footer>
  </div>
</section>`,
}
