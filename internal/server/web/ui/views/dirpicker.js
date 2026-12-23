// Vue is loaded globally by index.html.
const { ref, computed, onMounted, onBeforeUnmount } = window.Vue
import UiIcon from '../icons.js'

export default {
  name: 'DirPickerModal',
  components: { UiIcon },
  props: {
    fsContext: { type: Object, required: true },
    initialPath: { type: String, default: '' },
    listDir: { type: Function, required: true },
    createDir: { type: Function, required: true },
    refreshContext: { type: Function, required: true },
    canNativePick: { type: Boolean, default: false },
    canOpenSettings: { type: Boolean, default: false },
  },
  emits: ['close', 'select', 'native-pick', 'open-settings'],
  setup(props, { emit }) {
    const loading = ref(false)
    const error = ref('')
    const currentPath = ref('')
    const displayPath = ref('')
    const currentRoot = ref('')
    const parentPath = ref('')
    const writable = ref(false)
    const truncated = ref(false)
    const breadcrumbs = ref([])
    const entries = ref([])

    const creating = ref(false)
    const newFolderName = ref('')
    const createBusy = ref(false)
    const newFolderInput = ref(null)

    const roots = computed(() => Array.isArray(props.fsContext.authorizedPaths) ? props.fsContext.authorizedPaths : [])
    const hasRoots = computed(() => roots.value.length > 0)

    async function browse(path) {
      if (!path) return
      loading.value = true
      error.value = ''
      creating.value = false
      newFolderName.value = ''
      try {
        const res = await props.listDir(path)
        currentPath.value = res.path || path
        displayPath.value = res.displayPath || res.path || path
        currentRoot.value = res.root || ''
        parentPath.value = res.parent || ''
        writable.value = Boolean(res.writable)
        truncated.value = Boolean(res.truncated)
        breadcrumbs.value = Array.isArray(res.breadcrumbs) ? res.breadcrumbs : []
        entries.value = Array.isArray(res.entries) ? res.entries : []
      } catch (err) {
        error.value = (err && err.message) || '读取目录失败。'
      } finally {
        loading.value = false
      }
    }

    async function initBrowse() {
      const availableRoots = roots.value
      if (props.initialPath) {
        try {
          await browse(props.initialPath)
          if (!error.value) return
        } catch (e) { /* fall back to first root */ }
      }
      if (availableRoots.length > 0) {
        await browse(availableRoots[0].path)
      }
    }

    async function reloadAll() {
      error.value = ''
      await props.refreshContext(currentPath.value || props.initialPath)
      if (currentPath.value) {
        await browse(currentPath.value)
      } else if (roots.value.length > 0) {
        await browse(roots.value[0].path)
      }
    }

    function openCreateForm() {
      if (!writable.value || loading.value) return
      creating.value = true
      newFolderName.value = ''
      error.value = ''
      setTimeout(() => {
        if (newFolderInput.value) newFolderInput.value.focus()
      }, 20)
    }

    async function submitCreate() {
      const name = newFolderName.value.trim()
      if (!name || createBusy.value) return
      createBusy.value = true
      error.value = ''
      try {
        const created = await props.createDir(currentPath.value, name)
        creating.value = false
        newFolderName.value = ''
        await browse(created.path || currentPath.value)
      } catch (err) {
        error.value = (err && err.message) || '创建文件夹失败。'
      } finally {
        createBusy.value = false
      }
    }

    function confirmSelect() {
      if (!currentPath.value || !writable.value) return
      emit('select', { path: currentPath.value, displayPath: displayPath.value })
    }

    function onKey(event) {
      if (event.key === 'Escape') {
        event.stopImmediatePropagation()
        event.stopPropagation()
        if (creating.value) {
          creating.value = false
        } else {
          emit('close')
        }
      }
    }

    onMounted(() => {
      window.addEventListener('keydown', onKey, true)
      initBrowse()
    })
    onBeforeUnmount(() => {
      window.removeEventListener('keydown', onKey, true)
    })

    return {
      loading, error, currentPath, displayPath, currentRoot, parentPath, writable, truncated, breadcrumbs, entries,
      creating, newFolderName, createBusy, newFolderInput, roots, hasRoots,
      browse, reloadAll, openCreateForm, submitCreate, confirmSelect,
    }
  },
  template: `
<div class="overlay z-top" @click.self="$emit('close')">
  <div class="modal dirpicker-modal" role="dialog" aria-modal="true" aria-labelledby="dirpicker-title">
    <span class="modal-handle" aria-hidden="true"></span>
    <header class="modal-head">
      <div>
        <h3 id="dirpicker-title">选择保存目录</h3>
        <p>浏览已授权目录，或新建一个子文件夹</p>
      </div>
      <div class="dirpicker-head-actions">
        <button class="icon-btn" :class="{'is-spinning': loading}" title="刷新目录" aria-label="刷新目录" :disabled="loading" @click="reloadAll"><UiIcon name="refresh"/></button>
        <button class="icon-btn" aria-label="关闭" @click="$emit('close')"><UiIcon name="close"/></button>
      </div>
    </header>

    <div class="dirpicker-body">
      <div class="dirpicker-roots" v-if="hasRoots">
        <button
          v-for="r in roots"
          :key="r.path"
          class="chip"
          :class="{on: currentRoot === r.path}"
          :title="r.displayPath"
          @click="browse(r.path)"
        >
          <UiIcon name="folder"/>
          <span>{{ r.displayPath || r.name }}</span>
        </button>
      </div>

      <div class="dirpicker-nav" v-if="currentPath">
        <div class="crumbs">
          <template v-for="(crumb, idx) in breadcrumbs" :key="crumb.path">
            <span v-if="idx > 0" class="crumb-sep">/</span>
            <button
              class="crumb"
              :class="{current: idx === breadcrumbs.length - 1}"
              @click="browse(crumb.path)"
            >{{ crumb.name }}</button>
          </template>
        </div>
        <div class="dirpicker-nav-actions">
          <button v-if="parentPath" class="btn btn-ghost btn-sm" :disabled="loading" @click="browse(parentPath)"><UiIcon name="chevronLeft"/>上级目录</button>
          <button v-if="writable" class="btn btn-ghost btn-sm" :disabled="loading" @click="openCreateForm">
            <UiIcon name="folderPlus"/>新建文件夹
          </button>
        </div>
      </div>

      <form class="dirpicker-mkdir" v-if="creating" @submit.prevent="submitCreate">
        <div class="input">
          <UiIcon name="folderPlus"/>
          <input
            ref="newFolderInput"
            v-model="newFolderName"
            placeholder="输入新文件夹名称，例如 LUMIX-S9"
            maxlength="128"
            spellcheck="false"
            :disabled="createBusy"
          />
        </div>
        <button type="submit" class="btn btn-primary btn-sm" :disabled="!newFolderName.trim() || createBusy">创建</button>
        <button type="button" class="btn btn-ghost btn-sm" :disabled="createBusy" @click="creating = false">取消</button>
      </form>

      <div class="dirpicker-stage">
        <div class="empty" v-if="!hasRoots && !loading">
          <span class="empty-ico"><UiIcon name="folder"/></span>
          <strong>尚未授权可访问目录</strong>
          <p v-if="fsContext.inFnos">请先通过飞牛文件选择器授权保存目录，或在 fnOS「系统设置 → 应用 → 松下同步 → 文件夹授权」中添加可写目录后刷新。</p>
          <p v-else>当前没有可浏览的目录，请刷新重试。</p>
          <div class="empty-actions">
            <button v-if="canNativePick" class="btn btn-primary btn-sm" @click="$emit('native-pick')"><UiIcon name="folder"/>打开飞牛文件选择器</button>
            <button v-if="canOpenSettings" class="btn btn-ghost btn-sm" @click="$emit('open-settings')"><UiIcon name="external"/>打开应用设置</button>
            <button class="btn btn-ghost btn-sm" @click="reloadAll"><UiIcon name="refresh"/>刷新</button>
          </div>
        </div>

        <div class="empty" v-else-if="loading && entries.length === 0">
          <span class="empty-ico busy"><UiIcon name="refresh"/></span>
          <strong>正在读取目录…</strong>
        </div>

        <div class="empty" v-else-if="error && !currentPath">
          <span class="empty-ico alert"><UiIcon name="alert"/></span>
          <strong>无法打开目录</strong>
          <p>{{ error }}</p>
          <div class="empty-actions"><button class="btn btn-ghost btn-sm" @click="reloadAll"><UiIcon name="refresh"/>重试</button></div>
        </div>

        <div class="empty" v-else-if="entries.length === 0">
          <span class="empty-ico"><UiIcon name="folder"/></span>
          <strong>此目录下没有子文件夹</strong>
          <p>可以直接点击下方「选择此目录」将照片和视频保存到当前位置，或新建一个子文件夹。</p>
        </div>

        <ul class="dir-list" v-else :class="{loading}">
          <li v-for="entry in entries" :key="entry.path">
            <button class="dir-row" @click="browse(entry.path)">
              <span class="dir-row-ico"><UiIcon name="folder"/></span>
              <span class="dir-row-name">{{ entry.name }}</span>
              <span class="dir-row-tag" v-if="!entry.writable">只读</span>
              <UiIcon name="chevron"/>
            </button>
          </li>
        </ul>
      </div>

      <p class="dirpicker-note" v-if="truncated">目录项较多，当前仅展示前 500 个子文件夹。</p>
      <p class="callout error" v-if="error && currentPath"><UiIcon name="alert"/><span>{{ error }}</span></p>
      <p class="callout warn" v-else-if="currentPath && !writable">
        <UiIcon name="alert"/>
        <span>当前目录没有写入权限，请选择或授权一个可写文件夹。</span>
      </p>
    </div>

    <footer class="modal-foot dirpicker-foot">
      <div class="dirpicker-selected" :title="displayPath || currentPath">
        <small>当前位置</small>
        <strong>{{ displayPath || currentPath || '未选择' }}</strong>
      </div>
      <div>
        <button class="btn btn-ghost" @click="$emit('close')">取消</button>
        <button class="btn btn-primary" :disabled="!currentPath || !writable || loading" @click="confirmSelect">
          <UiIcon name="check"/>选择此目录
        </button>
      </div>
    </footer>
  </div>
</div>`,
}
