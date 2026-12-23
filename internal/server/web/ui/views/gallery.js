// Vue is loaded globally by index.html.
const { ref, reactive, computed, watch, onMounted, onBeforeUnmount } = window.Vue
import UiIcon from '../icons.js'
import { formatBytes } from '../core.js'

function formatPhotoDate(raw) {
  if (!raw) return '—'
  // Panasonic DC-S9 emits local timestamps like "2026-06-19T16:48:51+127:127" (invalid TZ offset).
  const match = /^(\d{4})-(\d{2})-(\d{2})[T ](\d{2}):(\d{2})/.exec(raw.trim())
  if (match) return `${match[1]}/${match[2]}/${match[3]} ${match[4]}:${match[5]}`
  const date = new Date(raw)
  if (Number.isNaN(date.getTime())) return raw.slice(0, 16)
  return date.toLocaleString('zh-CN', { year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' })
}

export default {
  name: 'GalleryView',
  components: { UiIcon },
  props: {
    pairing: Object,
    config: Object,
    task: Object,
    syncStarting: Boolean,
    loadGallery: Function,
    thumbUrl: Function,
    deletePhotos: Function,
  },
  emits: ['start-task', 'open-connection', 'edit-settings'],
  setup(props, { emit }) {
    const pageSize = 24
    const loading = ref(false)
    const errorMsg = ref('')
    const order = ref('desc')
    const jumpInput = ref('1')
    const stageEl = ref(null)
    const data = reactive({
      objectId: '0',
      order: 'desc',
      start: 0,
      limit: pageSize,
      returned: 0,
      total: 0,
      containers: [],
      items: [],
      camera: '',
    })
    const breadcrumbs = ref([{ id: '0', title: '相机存储' }])
    const selected = ref(new Set())
    const selectedMeta = ref(new Map())
    const brokenThumbs = ref(new Set())
    const brokenPreviews = ref(new Set())
    const lightboxIndex = ref(-1)
    const actionNotice = reactive({ tone: '', text: '' })
    let noticeTimer = 0

    const deleteDialog = reactive({
      open: false,
      mode: 'selected',
      items: [],
      syncedCount: 0,
      deleteCamera: false,
      deleteNas: false,
      submitting: false,
      error: '',
    })

    const busy = computed(() => props.task.state === 'running' || Boolean(props.syncStarting))
    const selectedCount = computed(() => selected.value.size)
    const selectedSyncedCount = computed(() => {
      let count = 0
      for (const id of selected.value) {
        const meta = selectedMeta.value.get(id)
        if (meta && meta.synced) count++
      }
      return count
    })
    const allPageSelected = computed(() => data.items.length > 0 && data.items.every((item) => selected.value.has(item.id)))
    const pageIndex = computed(() => Math.floor(data.start / pageSize) + 1)
    const totalPages = computed(() => Math.max(1, Math.ceil((data.total || 0) / pageSize)))
    const activeItem = computed(() => (lightboxIndex.value >= 0 && lightboxIndex.value < data.items.length ? data.items[lightboxIndex.value] : null))
    const pageTokens = computed(() => {
      const total = totalPages.value
      const cur = pageIndex.value
      if (total <= 7) return Array.from({ length: total }, (_, i) => i + 1)
      const pages = new Set([1, total, cur, cur - 1, cur + 1])
      if (cur <= 3) { pages.add(2); pages.add(3); pages.add(4) }
      if (cur >= total - 2) { pages.add(total - 1); pages.add(total - 2); pages.add(total - 3) }
      const sorted = Array.from(pages).filter((p) => p >= 1 && p <= total).sort((a, b) => a - b)
      const tokens = []
      for (let i = 0; i < sorted.length; i++) {
        if (i > 0 && sorted[i] - sorted[i - 1] > 1) tokens.push('…')
        tokens.push(sorted[i])
      }
      return tokens
    })

    const canConfirmDelete = computed(() => {
      if (!deleteDialog.open || deleteDialog.submitting || deleteDialog.items.length === 0) return false
      return deleteDialog.deleteCamera || (deleteDialog.syncedCount > 0 && deleteDialog.deleteNas)
    })

    const deleteConfirmLabel = computed(() => {
      if (deleteDialog.submitting) return '正在删除…'
      const delCam = deleteDialog.deleteCamera
      const delNas = deleteDialog.syncedCount > 0 && deleteDialog.deleteNas
      if (delCam && delNas) return '确认同时删除相机和 NAS'
      if (delCam) return '确认删除相机媒体'
      if (delNas) return '确认删除 NAS 媒体'
      return '请先选择删除范围'
    })

    const deleteWarningText = computed(() => {
      const delCam = deleteDialog.deleteCamera
      const delNas = deleteDialog.syncedCount > 0 && deleteDialog.deleteNas
      if (delCam && delNas) {
        return '二次确认：将同时永久删除相机存储卡上的原文件和 NAS 已同步文件，此操作不可撤销。'
      }
      if (delCam && deleteDialog.syncedCount === 0) {
        return '二次确认：所选媒体尚未同步到 NAS，从相机永久删除后将彻底丢失且无法恢复。'
      }
      if (delCam) {
        return '二次确认：所选媒体将从相机存储卡永久删除且无法恢复，请确认已完成备份。'
      }
      if (delNas) {
        return '二次确认：将从 NAS 保存目录永久删除已同步的本地文件，相机中的原图不受影响。'
      }
      return '请至少勾选一项要删除的位置（相机媒体或 NAS 媒体）。'
    })

    function showNotice(tone, text) {
      if (noticeTimer) {
        clearTimeout(noticeTimer)
        noticeTimer = 0
      }
      actionNotice.tone = tone
      actionNotice.text = text
      if (tone === 'ok') {
        noticeTimer = setTimeout(() => {
          actionNotice.text = ''
          noticeTimer = 0
        }, 5000)
      }
    }

    function clearNotice() {
      if (noticeTimer) {
        clearTimeout(noticeTimer)
        noticeTimer = 0
      }
      actionNotice.text = ''
    }

    function photoThumbUrl(item, size = 'thumb') {
      if (!item) return ''
      return props.thumbUrl(item.id, size, item.synced ? 'nas' : 'cam')
    }

    async function fetchPage(objectId, start, refresh = false, opts = {}) {
      if (!props.pairing.paired) return
      loading.value = true
      errorMsg.value = ''
      try {
        const res = await props.loadGallery({ objectId, start, limit: pageSize, order: order.value, refresh })
        data.objectId = res.objectId || objectId
        data.order = res.order || order.value
        data.start = res.start || 0
        data.limit = res.limit || pageSize
        data.returned = res.returned || 0
        data.total = res.total || 0
        data.containers = res.containers || []
        data.items = res.items || []
        data.camera = res.camera || ''
        jumpInput.value = String(Math.floor(data.start / pageSize) + 1)
        brokenThumbs.value = new Set()
        brokenPreviews.value = new Set()

        // Keep selectedMeta synced with latest item metadata from server.
        if (selectedMeta.value.size > 0) {
          const nextMeta = new Map(selectedMeta.value)
          for (const item of data.items) {
            if (nextMeta.has(item.id)) {
              nextMeta.set(item.id, { id: item.id, title: item.title, synced: Boolean(item.synced) })
            }
          }
          selectedMeta.value = nextMeta
        }

        if (typeof opts.preserveLightboxIndex === 'number' && opts.preserveLightboxIndex >= 0 && data.items.length > 0) {
          lightboxIndex.value = Math.min(opts.preserveLightboxIndex, data.items.length - 1)
        } else {
          lightboxIndex.value = -1
        }
        if (!opts.keepScroll && stageEl.value) stageEl.value.scrollTop = 0
      } catch (err) {
        errorMsg.value = err.message || '读取相机媒体失败。'
      } finally {
        loading.value = false
      }
    }

    function toggleOrder() {
      order.value = order.value === 'desc' ? 'asc' : 'desc'
      fetchPage(data.objectId, 0, false)
    }

    function goToPage(page) {
      if (loading.value) return
      const target = Math.min(totalPages.value, Math.max(1, Math.floor(Number(page) || 1)))
      jumpInput.value = String(target)
      const targetStart = (target - 1) * pageSize
      if (targetStart === data.start) return
      fetchPage(data.objectId, targetStart, false)
    }

    function jumpToInput() {
      goToPage(jumpInput.value)
    }

    function openFolder(folder) {
      breadcrumbs.value = [...breadcrumbs.value, { id: folder.id, title: folder.title }]
      fetchPage(folder.id, 0, false)
    }

    function jumpBreadcrumb(index) {
      const target = breadcrumbs.value[index]
      if (!target) return
      breadcrumbs.value = breadcrumbs.value.slice(0, index + 1)
      fetchPage(target.id, 0, false)
    }

    function toggleSelect(itemOrId) {
      const id = typeof itemOrId === 'string' ? itemOrId : itemOrId.id
      const item = typeof itemOrId === 'string' ? data.items.find((it) => it.id === id) : itemOrId
      const next = new Set(selected.value)
      const nextMeta = new Map(selectedMeta.value)
      if (next.has(id)) {
        next.delete(id)
        nextMeta.delete(id)
      } else {
        next.add(id)
        nextMeta.set(id, { id, title: item ? item.title : id, synced: Boolean(item && item.synced) })
      }
      selected.value = next
      selectedMeta.value = nextMeta
    }

    function toggleSelectPage() {
      const next = new Set(selected.value)
      const nextMeta = new Map(selectedMeta.value)
      if (allPageSelected.value) {
        for (const item of data.items) {
          next.delete(item.id)
          nextMeta.delete(item.id)
        }
      } else {
        for (const item of data.items) {
          next.add(item.id)
          nextMeta.set(item.id, { id: item.id, title: item.title, synced: Boolean(item.synced) })
        }
      }
      selected.value = next
      selectedMeta.value = nextMeta
    }

    function clearSelection() {
      selected.value = new Set()
      selectedMeta.value = new Map()
    }

    function onThumbError(id) {
      const next = new Set(brokenThumbs.value)
      next.add(id)
      brokenThumbs.value = next
    }

    function onPreviewError(id) {
      const next = new Set(brokenPreviews.value)
      next.add(id)
      brokenPreviews.value = next
    }

    function openLightbox(index) {
      lightboxIndex.value = index
    }

    function closeLightbox() {
      lightboxIndex.value = -1
    }

    function stepLightbox(delta) {
      if (lightboxIndex.value < 0) return
      const next = lightboxIndex.value + delta
      if (next >= 0 && next < data.items.length) lightboxIndex.value = next
    }

    function openDeleteDialog(mode, targetItems) {
      if (!targetItems || targetItems.length === 0 || busy.value) return
      const syncedCount = targetItems.filter((it) => it.synced).length
      deleteDialog.mode = mode
      deleteDialog.items = targetItems
      deleteDialog.syncedCount = syncedCount
      deleteDialog.deleteCamera = syncedCount === 0
      deleteDialog.deleteNas = syncedCount > 0
      deleteDialog.submitting = false
      deleteDialog.error = ''
      deleteDialog.open = true
    }

    function openDeleteSelected() {
      if (selected.value.size === 0) return
      const currentById = new Map(data.items.map((it) => [it.id, it]))
      const list = []
      for (const id of selected.value) {
        const cur = currentById.get(id)
        if (cur) {
          list.push({ id: cur.id, title: cur.title, synced: Boolean(cur.synced) })
        } else {
          const meta = selectedMeta.value.get(id)
          list.push({ id, title: meta ? meta.title : id, synced: Boolean(meta && meta.synced) })
        }
      }
      openDeleteDialog('selected', list)
    }

    function openDeleteSingle(item) {
      if (!item) return
      openDeleteDialog('single', [{ id: item.id, title: item.title, synced: Boolean(item.synced) }])
    }

    function closeDeleteDialog() {
      if (deleteDialog.submitting) return
      deleteDialog.open = false
      deleteDialog.error = ''
    }

    async function confirmDelete() {
      if (!canConfirmDelete.value || !props.deletePhotos) return
      const delCam = deleteDialog.deleteCamera
      const delNas = deleteDialog.syncedCount > 0 && deleteDialog.deleteNas
      const target = delCam && delNas ? 'both' : delCam ? 'camera' : 'nas'
      const itemIds = deleteDialog.items.map((it) => it.id)

      deleteDialog.submitting = true
      deleteDialog.error = ''
      try {
        const res = await props.deletePhotos({ itemIds, target })
        const results = Array.isArray(res.results) ? res.results : []
        const cameraDeletedIds = new Set(results.filter((r) => r.cameraDeleted).map((r) => r.id))
        const nasDeletedIds = new Set(results.filter((r) => r.nasDeleted).map((r) => r.id))

        if (res.failed > 0 && cameraDeletedIds.size === 0 && nasDeletedIds.size === 0) {
          deleteDialog.error = res.message || '删除媒体失败，请重试。'
          return
        }

        // Update synced flags for NAS-deleted items that remain on the camera.
        if (nasDeletedIds.size > 0) {
          const nextMeta = new Map(selectedMeta.value)
          const nextBroken = new Set(brokenThumbs.value)
          for (const item of data.items) {
            if (nasDeletedIds.has(item.id)) {
              item.synced = false
              nextBroken.delete(item.id)
            }
          }
          for (const id of nasDeletedIds) {
            if (nextMeta.has(id)) {
              const prev = nextMeta.get(id)
              nextMeta.set(id, { ...prev, synced: false })
            }
          }
          selectedMeta.value = nextMeta
          brokenThumbs.value = nextBroken
        }

        const wasLightboxOpen = lightboxIndex.value >= 0
        const prevLightboxIdx = lightboxIndex.value

        // Remove camera-deleted items from selection and refresh current page from camera.
        if (cameraDeletedIds.size > 0) {
          const nextSelected = new Set(selected.value)
          const nextMeta = new Map(selectedMeta.value)
          for (const id of cameraDeletedIds) {
            nextSelected.delete(id)
            nextMeta.delete(id)
          }
          selected.value = nextSelected
          selectedMeta.value = nextMeta

          const remainingOnPage = data.items.filter((it) => !cameraDeletedIds.has(it.id)).length
          let nextStart = data.start
          if (remainingOnPage === 0 && data.start > 0) {
            nextStart = Math.max(0, data.start - pageSize)
          }
          deleteDialog.open = false
          showNotice(res.failed > 0 ? 'warn' : 'ok', res.message || '媒体已删除。')
          await fetchPage(data.objectId, nextStart, false, {
            preserveLightboxIndex: wasLightboxOpen ? prevLightboxIdx : -1,
            keepScroll: true,
          })
          return
        }

        deleteDialog.open = false
        showNotice(res.failed > 0 ? 'warn' : 'ok', res.message || '媒体已删除。')
      } catch (err) {
        deleteDialog.error = (err && err.message) || '删除媒体失败，请稍后重试。'
      } finally {
        deleteDialog.submitting = false
      }
    }

    function syncSelected() {
      if (selected.value.size === 0) return
      emit('start-task', { mode: 'selected', itemIds: Array.from(selected.value) })
    }

    function syncSingle(item) {
      if (!item) return
      closeLightbox()
      emit('start-task', { mode: 'selected', itemIds: [item.id] })
    }

    function syncIncremental() {
      emit('start-task', { mode: 'incremental' })
    }

    function syncFull() {
      emit('start-task', { mode: 'full' })
    }

    function prevPage() {
      if (data.start <= 0 || loading.value) return
      fetchPage(data.objectId, Math.max(0, data.start - pageSize), false)
    }

    function nextPage() {
      if (data.start + data.returned >= data.total || loading.value) return
      fetchPage(data.objectId, data.start + pageSize, false)
    }

    function onKey(event) {
      if (deleteDialog.open) {
        if (event.key === 'Escape') {
          event.stopPropagation()
          closeDeleteDialog()
        }
        return
      }
      if (lightboxIndex.value < 0) return
      if (event.key === 'Escape') {
        event.stopPropagation()
        closeLightbox()
      } else if (event.key === 'ArrowLeft') {
        stepLightbox(-1)
      } else if (event.key === 'ArrowRight') {
        stepLightbox(1)
      }
    }

    watch(() => props.pairing.paired, (paired) => {
      if (paired && data.items.length === 0 && data.containers.length === 0 && !loading.value) {
        fetchPage('0', 0, false)
      }
    })

    onMounted(() => {
      window.addEventListener('keydown', onKey)
      if (props.pairing.paired) {
        fetchPage('0', 0, false)
      }
    })

    onBeforeUnmount(() => {
      window.removeEventListener('keydown', onKey)
      if (noticeTimer) {
        clearTimeout(noticeTimer)
        noticeTimer = 0
      }
    })

    return {
      loading, errorMsg, order, jumpInput, stageEl, data, breadcrumbs, selected, brokenThumbs, brokenPreviews, lightboxIndex,
      actionNotice, deleteDialog,
      busy, selectedCount, selectedSyncedCount, allPageSelected, pageIndex, totalPages, pageTokens, activeItem,
      canConfirmDelete, deleteConfirmLabel, deleteWarningText,
      photoThumbUrl, fetchPage, toggleOrder, goToPage, jumpToInput, openFolder, jumpBreadcrumb, toggleSelect, toggleSelectPage, clearSelection,
      onThumbError, onPreviewError, openLightbox, closeLightbox, stepLightbox,
      openDeleteSelected, openDeleteSingle, closeDeleteDialog, confirmDelete, clearNotice,
      syncSelected, syncSingle, syncIncremental, syncFull, prevPage, nextPage,
      formatBytes, formatPhotoDate,
    }
  },
  template: `
<section class="page gallery-page">
  <header class="page-head gallery-head">
    <div class="page-head-copy">
      <h2>相机媒体</h2>
      <p v-if="pairing.paired">
        {{ data.camera || pairing.camera || 'LUMIX' }} · 共 {{ data.total }} 项
        <template v-if="selectedCount"> · 已选 <b>{{ selectedCount }}</b> 项</template>
      </p>
      <p v-else>浏览相机 SD 卡中的照片与视频，支持按需勾选同步、增量同步或全量同步。</p>
    </div>
  </header>

  <div class="notice" v-if="actionNotice.text" :class="'tone-' + (actionNotice.tone === 'warn' ? 'warn' : 'ok')" role="status">
    <UiIcon :name="actionNotice.tone === 'warn' ? 'alert' : 'check'"/>
    <span>{{ actionNotice.text }}</span>
    <button class="x" aria-label="关闭提示" @click="clearNotice"><UiIcon name="close" :size="13"/></button>
  </div>

  <div class="selbar" v-if="pairing.paired && selectedCount">
    <span>
      已选中 <strong>{{ selectedCount }}</strong> 项媒体
      <template v-if="selectedSyncedCount"> · 其中 <strong>{{ selectedSyncedCount }}</strong> 项已同步</template>
    </span>
    <div class="selbar-actions">
      <button class="btn btn-primary btn-sm" :disabled="busy" @click="syncSelected">
        <UiIcon name="play"/>同步选中 ({{ selectedCount }})
      </button>
      <button class="btn btn-danger-ghost btn-sm" :disabled="busy || loading" @click="openDeleteSelected">
        <UiIcon name="trash"/>删除
      </button>
      <button class="btn btn-ghost btn-sm" @click="clearSelection">清空</button>
    </div>
  </div>

  <div class="gallery-shell">
    <div class="gallery-bar" v-if="pairing.paired" style="border:0;border-radius:0;box-shadow:none;border-bottom:1px solid var(--line)">
      <div class="gallery-bar-left">
        <div class="crumbs">
          <template v-for="(crumb, idx) in breadcrumbs" :key="crumb.id + '-' + idx">
            <span v-if="idx > 0" class="crumb-sep">/</span>
            <button class="crumb" :class="{current: idx === breadcrumbs.length - 1}" @click="jumpBreadcrumb(idx)">
              {{ crumb.title }}
            </button>
          </template>
        </div>
        <button v-for="folder in data.containers" :key="folder.id" class="chip" @click="openFolder(folder)">
          <UiIcon name="folder"/><span>{{ folder.title }}</span>
        </button>
      </div>
      <div class="gallery-bar-right">
        <div class="seg" role="group" aria-label="排序">
          <button :class="{on: order === 'desc'}" :disabled="loading || busy" @click="order === 'desc' ? null : toggleOrder()">最新优先</button>
          <button :class="{on: order === 'asc'}" :disabled="loading || busy" @click="order === 'asc' ? null : toggleOrder()">最早优先</button>
        </div>
        <button class="icon-btn" :class="{'is-spinning': loading}" :disabled="loading || busy" title="刷新媒体列表" aria-label="刷新媒体列表" @click="fetchPage(data.objectId, data.start, true)"><UiIcon name="refresh"/></button>
        <button class="btn btn-ghost btn-sm" v-if="data.items.length" :disabled="loading" @click="toggleSelectPage">
          <UiIcon name="check"/>{{ allPageSelected ? '取消全选' : '全选本页' }}
        </button>
        <button class="btn btn-ghost btn-sm" :disabled="busy" title="定位本地最新媒体在相机中的位置，仅拉取该媒体之后的新增照片和视频" @click="syncIncremental">
          <UiIcon name="bolt"/>增量同步
        </button>
        <button class="btn btn-ghost btn-sm" :disabled="busy" title="对比本地目录与相机全部媒体，仅下载缺失的照片和视频并跳过已存在文件" @click="syncFull">
          <UiIcon name="layers"/>全量同步
        </button>
      </div>
    </div>

    <div class="gallery-stage" ref="stageEl">
      <div class="empty" v-if="!pairing.paired">
        <span class="empty-ico"><UiIcon name="camera"/></span>
        <strong>尚未连接相机</strong>
        <p>请先在「相机连接」页完成局域网配对；打开媒体浏览时会自动将相机切换到回放模式。</p>
        <div class="empty-actions">
          <button class="btn btn-primary" @click="$emit('open-connection')"><UiIcon name="connect"/>前往相机连接</button>
        </div>
      </div>

      <div class="empty" v-else-if="loading && data.items.length === 0 && data.containers.length === 0">
        <span class="empty-ico busy"><UiIcon name="refresh"/></span>
        <strong>正在读取相机图库…</strong>
        <p>首次浏览会自动切换相机到回放模式并等待 SD 卡媒体库就绪，请稍候。</p>
      </div>

      <div class="empty" v-else-if="errorMsg">
        <span class="empty-ico alert"><UiIcon name="alert"/></span>
        <strong>无法加载媒体列表</strong>
        <p>{{ errorMsg }}</p>
        <div class="empty-actions">
          <button class="btn btn-primary" @click="fetchPage(data.objectId, data.start, true)"><UiIcon name="refresh"/>重试</button>
        </div>
      </div>

      <div class="empty" v-else-if="data.items.length === 0 && data.containers.length === 0">
        <span class="empty-ico"><UiIcon name="image"/></span>
        <strong>当前目录没有媒体</strong>
        <p>相机存储卡中没有可显示的媒体文件，或可点击刷新重新读取。</p>
      </div>

      <div class="photo-grid" v-else-if="data.items.length > 0" :class="{loading}">
        <article
          v-for="(item, idx) in data.items"
          :key="item.id"
          class="photo"
          :class="{selected: selected.has(item.id)}"
          :style="{'--i': idx % 24}"
        >
          <div class="photo-thumb" @click="openLightbox(idx)">
            <img
              v-if="item.hasThumb && !brokenThumbs.has(item.id)"
              :src="photoThumbUrl(item, 'thumb')"
              :alt="item.title"
              loading="lazy"
              decoding="async"
              @error="onThumbError(item.id)"
            />
            <div v-else class="photo-ph">
              <UiIcon :name="item.kind === 'video' ? 'play' : 'image'"/>
              <span>{{ item.formats.join(' + ') }}</span>
            </div>

            <button
              class="photo-check"
              :class="{checked: selected.has(item.id)}"
              :aria-label="selected.has(item.id) ? '取消选中' : '选中媒体'"
              @click.stop="toggleSelect(item)"
            >
              <UiIcon v-if="selected.has(item.id)" name="check"/>
            </button>

            <div class="photo-badges">
              <span v-if="item.synced" class="pill synced">已同步</span>
              <span class="pill fmt">{{ item.formats.join('+') }}</span>
            </div>
          </div>

          <div class="photo-meta" @click="toggleSelect(item)">
            <strong :title="item.title">{{ item.title }}</strong>
            <div class="photo-sub">
              <span>{{ formatPhotoDate(item.date) }}</span>
              <span class="mono">{{ formatBytes(item.size) }}</span>
            </div>
          </div>
        </article>
      </div>
    </div>

    <footer class="gallery-foot" v-if="pairing.paired && data.total > 0">
      <span class="mono gallery-range">
        显示 {{ data.start + 1 }}–{{ data.start + data.returned }} / 共 {{ data.total }} 项
        <template v-if="!config.targetDirectory"> · <button class="link" @click="$emit('edit-settings')">尚未设置目标目录</button></template>
      </span>
      <div class="pager">
        <button class="btn btn-ghost btn-sm" :disabled="pageIndex <= 1 || loading" @click="prevPage">上一页</button>
        <span class="pager-compact mono">{{ pageIndex }} / {{ totalPages }}</span>
        <div class="page-pills" role="navigation" aria-label="分页导航">
          <template v-for="(token, idx) in pageTokens" :key="String(token) + '-' + idx">
            <span v-if="token === '…'" class="page-ellipsis">…</span>
            <button
              v-else
              class="page-pill mono"
              :class="{active: token === pageIndex}"
              :disabled="loading"
              @click="goToPage(token)"
            >{{ token }}</button>
          </template>
        </div>
        <button class="btn btn-ghost btn-sm" :disabled="pageIndex >= totalPages || loading" @click="nextPage">下一页</button>
        <form class="pager-jump" @submit.prevent="jumpToInput">
          <span>跳至</span>
          <input
            type="number"
            inputmode="numeric"
            min="1"
            :max="totalPages"
            v-model="jumpInput"
            :disabled="loading"
            aria-label="跳转页码"
          />
          <span>/ {{ totalPages }} 页</span>
          <button type="submit" class="btn btn-ghost btn-sm" :disabled="loading">跳转</button>
        </form>
      </div>
    </footer>
  </div>

  <div class="overlay z-top" v-if="activeItem" @click.self="closeLightbox">
    <div class="lightbox">
      <header class="lightbox-head">
        <div class="lightbox-title">
          <strong>{{ activeItem.title }}</strong>
          <small>{{ formatPhotoDate(activeItem.date) }} · {{ activeItem.formats.join(' + ') }} · {{ formatBytes(activeItem.size) }}<template v-if="activeItem.rawSize && activeItem.rawSize !== activeItem.size"> (RAW {{ formatBytes(activeItem.rawSize) }})</template></small>
        </div>
        <div class="lightbox-actions">
          <span v-if="activeItem.synced" class="pill synced">已同步</span>
          <button class="btn btn-ghost btn-sm desktop-only" @click="toggleSelect(activeItem)">
            <UiIcon name="check"/>{{ selected.has(activeItem.id) ? '已选中' : '选中' }}
          </button>
          <button class="btn btn-primary btn-sm desktop-only" :disabled="busy" @click="syncSingle(activeItem)">
            <UiIcon name="play"/>同步此媒体
          </button>
          <button class="btn btn-danger-ghost btn-sm desktop-only" :disabled="busy || loading" @click="openDeleteSingle(activeItem)">
            <UiIcon name="trash"/>删除
          </button>
          <button class="icon-btn" aria-label="关闭预览" @click="closeLightbox"><UiIcon name="close"/></button>
        </div>
      </header>
      <div class="lightbox-body">
        <button class="lightbox-nav prev" :disabled="lightboxIndex <= 0" aria-label="上一项" @click="stepLightbox(-1)">‹</button>
        <img
          v-if="activeItem.hasPreview && !brokenPreviews.has(activeItem.id)"
          :key="activeItem.id"
          :src="photoThumbUrl(activeItem, 'preview')"
          :alt="activeItem.title"
          @error="onPreviewError(activeItem.id)"
        />
        <div v-else class="photo-ph large">
          <UiIcon name="image"/><span>此媒体无预览图</span>
        </div>
        <button class="lightbox-nav next" :disabled="lightboxIndex >= data.items.length - 1" aria-label="下一项" @click="stepLightbox(1)">›</button>
      </div>
      <footer class="lightbox-mobile-bar">
        <button class="btn btn-ghost nav-only" :disabled="lightboxIndex <= 0" aria-label="上一项" @click="stepLightbox(-1)">‹</button>
        <button class="btn btn-ghost" @click="toggleSelect(activeItem)">
          <UiIcon name="check"/>{{ selected.has(activeItem.id) ? '已选' : '选中' }}
        </button>
        <button class="btn btn-primary" :disabled="busy" @click="syncSingle(activeItem)">
          <UiIcon name="play"/>同步
        </button>
        <button class="btn btn-danger-ghost" :disabled="busy || loading" @click="openDeleteSingle(activeItem)">
          <UiIcon name="trash"/>删除
        </button>
        <button class="btn btn-ghost nav-only" :disabled="lightboxIndex >= data.items.length - 1" aria-label="下一项" @click="stepLightbox(1)">›</button>
      </footer>
    </div>
  </div>

  <div class="overlay z-high" v-if="deleteDialog.open" @click.self="closeDeleteDialog">
    <div class="modal" role="dialog" aria-modal="true" aria-labelledby="delete-modal-title">
      <div class="modal-handle" aria-hidden="true"></div>
      <header class="modal-head">
        <div>
          <h3 id="delete-modal-title">确认删除媒体</h3>
          <p>删除操作不可撤销，请仔细确认范围。</p>
        </div>
        <button class="icon-btn" aria-label="关闭" :disabled="deleteDialog.submitting" @click="closeDeleteDialog">
          <UiIcon name="close"/>
        </button>
      </header>

      <div class="modal-body">
        <p class="delete-summary" v-if="deleteDialog.items.length === 1">
          目标媒体：<strong>{{ deleteDialog.items[0].title }}</strong>
          <span v-if="deleteDialog.syncedCount > 0" class="badge badge-ok">已同步</span>
          <span v-else class="badge badge-muted">未同步</span>
        </p>
        <p class="delete-summary" v-else>
          已选中 <strong>{{ deleteDialog.items.length }}</strong> 项媒体
          <template v-if="deleteDialog.syncedCount > 0">（其中 <strong>{{ deleteDialog.syncedCount }}</strong> 项已同步到 NAS）</template>
          <template v-else>（均尚未同步到 NAS）</template>
        </p>

        <div class="delete-options" role="group" aria-label="选择删除位置">
          <label class="delete-option" :class="{checked: deleteDialog.deleteCamera, disabled: deleteDialog.submitting}">
            <input type="checkbox" v-model="deleteDialog.deleteCamera" :disabled="deleteDialog.submitting"/>
            <span class="delete-opt-check" aria-hidden="true"><UiIcon v-if="deleteDialog.deleteCamera" name="check"/></span>
            <span class="delete-opt-ico camera"><UiIcon name="camera"/></span>
            <span class="delete-opt-copy">
              <strong>删除相机媒体</strong>
              <small v-if="deleteDialog.items.length === 1">从相机 SD 卡永久删除该原文件，删除后不可恢复。</small>
              <small v-else>从相机 SD 卡永久删除所选 {{ deleteDialog.items.length }} 项媒体，删除后不可恢复。</small>
            </span>
          </label>

          <label
            v-if="deleteDialog.syncedCount > 0"
            class="delete-option"
            :class="{checked: deleteDialog.deleteNas, disabled: deleteDialog.submitting}"
          >
            <input type="checkbox" v-model="deleteDialog.deleteNas" :disabled="deleteDialog.submitting"/>
            <span class="delete-opt-check" aria-hidden="true"><UiIcon v-if="deleteDialog.deleteNas" name="check"/></span>
            <span class="delete-opt-ico nas"><UiIcon name="folder"/></span>
            <span class="delete-opt-copy">
              <strong>删除 NAS 媒体</strong>
              <small v-if="deleteDialog.items.length === 1">删除 NAS 目录中已同步的文件（含同名 JPG / RAW / 视频），保留相机原文件。</small>
              <small v-else-if="deleteDialog.syncedCount === deleteDialog.items.length">删除 NAS 目录中已同步的 {{ deleteDialog.syncedCount }} 项媒体文件（含同名 JPG / RAW / 视频），保留相机原文件。</small>
              <small v-else>删除 NAS 目录中已同步的 {{ deleteDialog.syncedCount }} 项媒体文件（其余 {{ deleteDialog.items.length - deleteDialog.syncedCount }} 项未同步将自动跳过），保留相机原文件。</small>
            </span>
          </label>
        </div>

        <p :class="deleteDialog.deleteCamera ? 'callout error' : 'callout warn'">
          <UiIcon name="alert"/>
          <span>{{ deleteWarningText }}</span>
        </p>

        <p class="callout error" v-if="deleteDialog.error">{{ deleteDialog.error }}</p>
      </div>

      <footer class="modal-foot">
        <span class="kbd-hint desktop-only"><kbd>Esc</kbd> 取消</span>
        <div>
          <button class="btn btn-ghost" :disabled="deleteDialog.submitting" @click="closeDeleteDialog">取消</button>
          <button class="btn btn-danger" :disabled="!canConfirmDelete" @click="confirmDelete">
            <UiIcon name="trash"/>{{ deleteConfirmLabel }}
          </button>
        </div>
      </footer>
    </div>
  </div>
</section>`,
}
