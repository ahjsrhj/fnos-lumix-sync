// Vue is loaded globally by index.html.
const { ref, computed, onMounted, onBeforeUnmount } = window.Vue
import UiIcon from '../icons.js'
import DirPickerModal from './dirpicker.js'
import { getTrimRuntime, pickFnosDirectory, authorizeFnosDirectory, openInFileManager, openFnosAppSetting } from '../trim.js'

export default {
  name: 'SettingsModal',
  components: { UiIcon, DirPickerModal },
  props: {
    config: Object,
    fsContext: { type: Object, required: true },
    basePath: { type: String, default: '' },
    busy: Boolean,
    save: { type: Function, required: true },
    loadFsContext: { type: Function, required: true },
    listFsDir: { type: Function, required: true },
    createFsDir: { type: Function, required: true },
  },
  emits: ['close', 'saved'],
  setup(props, { emit }) {
    const draft = ref({ ...props.config })
    const message = ref('')
    const notice = ref('')
    const saving = ref(false)
    const picking = ref(false)
    const hostConnected = ref(false)
    const dirPickerOpen = ref(false)
    const showRefreshHint = ref(false)

    const canUseNativePicker = computed(() => hostConnected.value || (props.fsContext.inFnos && props.fsContext.openApiAvailable))
    const authorizedPaths = computed(() => Array.isArray(props.fsContext.authorizedPaths) ? props.fsContext.authorizedPaths : [])

    const targetPath = computed(() => (draft.value.targetDirectory || '').trim())
    const targetInfo = computed(() => {
      const path = targetPath.value
      if (!path) return null
      if (props.fsContext.target && props.fsContext.target.path === path) {
        return props.fsContext.target
      }
      const matched = authorizedPaths.value.find((item) => item.path === path)
      if (matched) return matched
      return { path, displayPath: path, exists: true, authorized: !props.fsContext.inFnos, readable: true, writable: true }
    })

    const targetDisplay = computed(() => {
      if (!targetInfo.value) return ''
      return targetInfo.value.displayPath || targetInfo.value.path
    })

    const targetStatus = computed(() => {
      if (!targetPath.value) return null
      const info = targetInfo.value
      if (!info) return null
      if (props.fsContext.inFnos && !info.authorized) {
        return { tone: 'warn', label: '需授权' }
      }
      if (!info.exists) {
        return { tone: 'warn', label: '目录不存在' }
      }
      if (!info.writable) {
        return { tone: 'alert', label: '不可写' }
      }
      return { tone: 'ok', label: '可写入' }
    })

    const needsReauth = computed(() => Boolean(targetPath.value && props.fsContext.inFnos && targetInfo.value && !targetInfo.value.authorized))

    async function syncFsContext(overridePath) {
      await props.loadFsContext(overridePath !== undefined ? overridePath : targetPath.value)
    }

    async function chooseDirectory() {
      if (props.busy || picking.value) return
      message.value = ''
      notice.value = ''

      if (canUseNativePicker.value) {
        picking.value = true
        try {
          const outcome = await pickFnosDirectory({
            appName: props.fsContext.appName || 'lumixsync',
            isAdmin: props.fsContext.isAdmin !== false,
            basePath: props.basePath,
            inFnos: props.fsContext.inFnos,
            openApiAvailable: props.fsContext.openApiAvailable,
          })
          if (outcome.status === 'selected' && outcome.path) {
            draft.value.targetDirectory = outcome.path
            showRefreshHint.value = false
            await syncFsContext(outcome.path)
            return
          }
          if (outcome.status === 'cancelled') {
            return
          }
          if (outcome.status === 'unsupported') {
            dirPickerOpen.value = true
            return
          }
          if (outcome.openedStandalone) {
            showRefreshHint.value = true
          }
          message.value = outcome.message || '打开飞牛文件选择器失败。'
        } finally {
          picking.value = false
        }
        return
      }

      dirPickerOpen.value = true
    }

    async function reauthorizeTarget() {
      if (props.busy || picking.value || !targetPath.value) return
      picking.value = true
      message.value = ''
      notice.value = ''
      try {
        const outcome = await authorizeFnosDirectory({
          path: targetPath.value,
          appName: props.fsContext.appName || 'lumixsync',
          isAdmin: props.fsContext.isAdmin !== false,
          basePath: props.basePath,
          inFnos: props.fsContext.inFnos,
          openApiAvailable: props.fsContext.openApiAvailable,
        })
        if (outcome.status === 'authorized' || outcome.status === 'selected') {
          await syncFsContext(targetPath.value)
          notice.value = '目录授权已更新。'
          return
        }
        if (outcome.status === 'cancelled') return
        if (outcome.status === 'unsupported') {
          await openFnosAppSetting(props.fsContext.appName || 'lumixsync')
          return
        }
        message.value = outcome.message || '重新授权失败，请尝试重新选择目录。'
      } finally {
        picking.value = false
      }
    }

    async function selectAuthorizedChip(item) {
      if (props.busy) return
      message.value = ''
      notice.value = ''
      draft.value.targetDirectory = item.path
      await syncFsContext(item.path)
    }

    async function onDirPicked(selected) {
      dirPickerOpen.value = false
      if (!selected || !selected.path) return
      message.value = ''
      notice.value = ''
      draft.value.targetDirectory = selected.path
      await syncFsContext(selected.path)
    }

    async function onNativePickFromModal() {
      dirPickerOpen.value = false
      await chooseDirectory()
    }

    async function openTargetInFileManager() {
      if (!targetPath.value) return
      await openInFileManager(targetPath.value, props.fsContext.appName || 'lumixsync')
    }

    async function openHostAppSettings() {
      await openFnosAppSetting(props.fsContext.appName || 'lumixsync')
    }

    async function refreshAuthStatus() {
      message.value = ''
      notice.value = ''
      await syncFsContext(targetPath.value)
      if (!targetPath.value && authorizedPaths.value.length > 0) {
        notice.value = '已刷新授权目录列表，请点击下方目录或继续浏览。'
      }
    }

    async function save() {
      if (saving.value) return
      if (targetPath.value && !targetPath.value.startsWith('/')) {
        message.value = '请通过文件系统选择有效的保存目录。'
        return
      }
      saving.value = true
      message.value = ''
      notice.value = ''
      const result = await props.save({
        cameraAddress: draft.value.cameraAddress.trim(),
        discoveryMethod: draft.value.discoveryMethod,
        targetDirectory: targetPath.value,
        syncType: draft.value.syncType,
        concurrency: 1,
        autoDisconnectAfterSync: Boolean(draft.value.autoDisconnectAfterSync),
      })
      saving.value = false
      if (result.ok) {
        await syncFsContext(targetPath.value)
        emit('saved')
        emit('close')
      } else {
        message.value = result.message
      }
    }

    function onKey(event) {
      if (dirPickerOpen.value) return
      if (event.key === 'Escape') emit('close')
      if ((event.metaKey || event.ctrlKey) && event.key === 'Enter') save()
    }

    onMounted(async () => {
      window.addEventListener('keydown', onKey)
      const [runtime] = await Promise.all([
        getTrimRuntime(props.fsContext.appName || 'lumixsync').catch(() => ({ hostConnected: false })),
        syncFsContext(targetPath.value),
      ])
      hostConnected.value = Boolean(runtime && runtime.hostConnected)
    })

    onBeforeUnmount(() => window.removeEventListener('keydown', onKey))

    return {
      draft, message, notice, saving, picking, hostConnected, dirPickerOpen, showRefreshHint,
      canUseNativePicker, authorizedPaths, targetPath, targetInfo, targetDisplay, targetStatus, needsReauth,
      chooseDirectory, reauthorizeTarget, selectAuthorizedChip, onDirPicked, onNativePickFromModal,
      openTargetInFileManager, openHostAppSettings, refreshAuthStatus, save,
    }
  },
  template: `
<div class="overlay" @click.self="$emit('close')">
  <div class="modal" role="dialog" aria-modal="true" aria-labelledby="settings-title">
    <span class="modal-handle" aria-hidden="true"></span>
    <header class="modal-head">
      <div><h3 id="settings-title">同步设置</h3><p>保存目录、同步内容、连接行为与相机地址</p></div>
      <button class="icon-btn" @click="$emit('close')" aria-label="关闭"><UiIcon name="close"/></button>
    </header>

    <div class="modal-body">
      <div class="field">
        <span class="field-label">保存目录<em>通过文件系统选择</em></span>
        <div class="dir-card" :class="{empty: !targetPath, invalid: targetStatus && targetStatus.tone === 'alert'}">
          <div class="dir-main">
            <span class="dir-ico"><UiIcon name="folder"/></span>
            <div class="dir-text">
              <strong v-if="targetPath" :title="targetDisplay">{{ targetDisplay }}</strong>
              <strong v-else class="ph">尚未选择保存目录</strong>
              <span class="raw mono" v-if="targetPath && targetDisplay !== targetPath" :title="targetPath">{{ targetPath }}</span>
            </div>
            <span class="badge" v-if="targetStatus" :class="targetStatus.tone === 'ok' ? 'badge-ok' : targetStatus.tone === 'warn' ? 'badge-warn' : 'badge-alert'">{{ targetStatus.label }}</span>
          </div>
          <div class="dir-actions">
            <button id="pick-target" type="button" class="btn btn-primary btn-sm" :disabled="busy || picking" @click="chooseDirectory">
              <UiIcon name="folder"/>{{ picking ? '打开选择器中…' : (targetPath ? '更换目录' : '选择目录') }}
            </button>
            <button
              v-if="canUseNativePicker && authorizedPaths.length > 0"
              type="button"
              class="btn btn-ghost btn-sm"
              :disabled="busy || picking"
              @click="dirPickerOpen = true"
            >浏览子目录</button>
            <button
              v-if="needsReauth"
              type="button"
              class="btn btn-ghost btn-sm"
              :disabled="busy || picking"
              @click="reauthorizeTarget"
            >重新授权</button>
            <button
              v-if="targetPath && hostConnected"
              type="button"
              class="btn btn-ghost btn-sm"
              title="在飞牛文件管理中打开"
              @click="openTargetInFileManager"
            ><UiIcon name="external"/>打开</button>
            <button
              v-if="hostConnected && fsContext.inFnos && (authorizedPaths.length === 0 || needsReauth)"
              type="button"
              class="btn btn-ghost btn-sm"
              title="打开飞牛应用设置与文件夹授权"
              @click="openHostAppSettings"
            ><UiIcon name="settings"/>应用权限</button>
            <button
              v-if="showRefreshHint || (fsContext.inFnos && authorizedPaths.length === 0)"
              type="button"
              class="btn btn-ghost btn-sm"
              :disabled="picking"
              @click="refreshAuthStatus"
            ><UiIcon name="refresh"/>刷新授权</button>
          </div>
        </div>

        <div class="auth-list" v-if="fsContext.inFnos && authorizedPaths.length > 0">
          <span class="lbl">已授权目录</span>
          <div class="auth-chips">
            <button
              v-for="item in authorizedPaths.slice(0, 6)"
              :key="item.path"
              type="button"
              class="chip"
              :class="{on: targetPath === item.path}"
              :disabled="busy"
              :title="item.displayPath"
              @click="selectAuthorizedChip(item)"
            >
              <UiIcon name="folder"/><span>{{ item.displayPath || item.name }}</span>
            </button>
          </div>
        </div>

        <span class="field-hint" v-if="fsContext.inFnos">通过飞牛文件系统选择并自动完成目录授权；同步的照片和视频直接写入该目录，同名文件不会覆盖。</span>
        <span class="field-hint" v-else>通过文件系统浏览并选择保存目录；同步的照片和视频直接写入该目录，同名文件不会覆盖。</span>
      </div>

      <div class="field">
        <span class="field-label">同步内容</span>
        <div class="seg" style="display:grid;grid-template-columns:1fr 1fr">
          <button type="button" :class="{on: draft.syncType === 'photos'}" @click="draft.syncType = 'photos'">照片 + 视频</button>
          <button type="button" :class="{on: draft.syncType === 'photos-and-raw'}" @click="draft.syncType = 'photos-and-raw'">照片 + 视频 + RAW</button>
        </div>
        <span class="field-hint">照片和视频始终同步；RAW 选项仅控制是否额外同步 RAW 原文件。</span>
      </div>

      <label class="setting-toggle" :class="{disabled: busy}">
        <span class="setting-toggle-copy">
          <strong>同步完成后自动断开相机连接 <em>默认开启</em></strong>
          <small>同步成功后释放相机会话并停止心跳；关闭后会保持连接，方便立即再次同步。</small>
        </span>
        <input type="checkbox" v-model="draft.autoDisconnectAfterSync" :disabled="busy"/>
        <span class="switch-ui" aria-hidden="true"></span>
      </label>

      <div class="field">
        <span class="field-label">并发下载<em>固定 1 路</em></span>
        <div class="stepper">
          <strong>1</strong>
          <span class="field-hint" style="margin:0">实机测试并发 2–3 路时相机会重置连接并丢一半文件，故固定串行下载。</span>
        </div>
      </div>

      <label class="field">
        <span class="field-label">相机地址<em>可选</em></span>
        <div class="input"><UiIcon name="wifi"/><input v-model="draft.cameraAddress" placeholder="留空则自动发现" spellcheck="false"/></div>
        <span class="field-hint">留空则通过 SSDP 自动发现；填写 IP 或主机名则直连探测，不包含路径与账号信息。</span>
      </label>

      <p class="callout warn" v-if="busy"><UiIcon name="alert"/><span>同步进行中，暂不能修改设置。</span></p>
      <p class="callout ok" v-if="notice"><UiIcon name="check"/><span>{{ notice }}</span></p>
      <p class="callout error" v-if="message"><UiIcon name="alert"/><span>{{ message }}</span></p>
    </div>

    <footer class="modal-foot">
      <span class="kbd-hint"><kbd>Esc</kbd> 关闭 · <kbd>⌘</kbd><kbd>↵</kbd> 保存</span>
      <div>
        <button type="button" class="btn btn-ghost" @click="$emit('close')">取消</button>
        <button id="save" type="button" class="btn btn-primary" :class="{'is-busy': saving}" :disabled="busy || saving || picking" @click="save"><UiIcon :name="saving ? 'refresh' : 'save'"/>{{ saving ? '保存中' : '保存设置' }}</button>
      </div>
    </footer>
  </div>

  <DirPickerModal
    v-if="dirPickerOpen"
    :fs-context="fsContext"
    :initial-path="targetPath"
    :list-dir="listFsDir"
    :create-dir="createFsDir"
    :refresh-context="loadFsContext"
    :can-native-pick="canUseNativePicker"
    :can-open-settings="hostConnected"
    @close="dirPickerOpen = false"
    @select="onDirPicked"
    @native-pick="onNativePickFromModal"
    @open-settings="openHostAppSettings"
  />
</div>`,
}
