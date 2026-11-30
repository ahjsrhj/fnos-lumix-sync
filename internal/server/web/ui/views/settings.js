// Vue is loaded globally by index.html.
const { ref, computed, onMounted, onBeforeUnmount } = window.Vue
import UiIcon from '../icons.js'

export default {
  name: 'SettingsModal',
  components: { UiIcon },
  props: { config: Object, busy: Boolean, save: { type: Function, required: true } },
  emits: ['close', 'saved'],
  setup(props, { emit }) {
    const draft = ref({ ...props.config })
    const message = ref('')
    const saving = ref(false)
    const valid = computed(() => {
      const target = draft.value.targetDirectory.trim()
      return target === '' || target.startsWith('/')
    })
    async function save() {
      if (saving.value) return
      if (!valid.value) { message.value = '目标目录必须是以 / 开头的绝对路径。'; return }
      saving.value = true
      message.value = ''
      const result = await props.save({
        cameraAddress: draft.value.cameraAddress.trim(),
        discoveryMethod: draft.value.discoveryMethod,
        targetDirectory: draft.value.targetDirectory.trim(),
        syncType: draft.value.syncType,
        concurrency: Number(draft.value.concurrency),
      })
      saving.value = false
      if (result.ok) { emit('saved'); emit('close') } else message.value = result.message
    }
    function onKey(event) {
      if (event.key === 'Escape') emit('close')
      if ((event.metaKey || event.ctrlKey) && event.key === 'Enter') save()
    }
    onMounted(() => window.addEventListener('keydown', onKey))
    onBeforeUnmount(() => window.removeEventListener('keydown', onKey))
    return { draft, message, saving, valid, save }
  },
  template: `
<div class="overlay" @click.self="$emit('close')">
  <div class="modal" role="dialog" aria-modal="true" aria-labelledby="settings-title">
    <header class="modal-head">
      <div><span class="kicker">SETTINGS</span><h3 id="settings-title">同步设置</h3></div>
      <button class="ghost icon" @click="$emit('close')" aria-label="关闭"><UiIcon name="close"/></button>
    </header>

    <div class="modal-body">
      <label class="field">
        <span>目标目录<em>绝对路径</em></span>
        <div class="input" :class="{invalid: !valid}"><UiIcon name="folder"/><input id="target" v-model="draft.targetDirectory" placeholder="/vol1/共享文件夹/照片" spellcheck="false"/></div>
        <small>文件直接写入该目录，同名文件不会覆盖。</small>
      </label>

      <div class="field">
        <span>同步内容</span>
        <div class="segmented">
          <button :class="{on: draft.syncType === 'photos'}" @click="draft.syncType = 'photos'">JPEG 照片</button>
          <button :class="{on: draft.syncType === 'photos-and-raw'}" @click="draft.syncType = 'photos-and-raw'">JPEG + RAW</button>
        </div>
      </div>

      <div class="field">
        <span>并发下载</span>
        <div class="stepper">
          <button @click="draft.concurrency = Math.max(1, Number(draft.concurrency) - 1)">−</button>
          <strong>{{ draft.concurrency }}</strong>
          <button @click="draft.concurrency = Math.min(8, Number(draft.concurrency) + 1)">+</button>
          <small>LAN 内建议 1–2，过高可能拖慢相机。</small>
        </div>
      </div>

      <label class="field">
        <span>相机地址<em>可选</em></span>
        <div class="input"><UiIcon name="wifi"/><input v-model="draft.cameraAddress" placeholder="留空则自动发现" spellcheck="false"/></div>
        <small>留空则通过 SSDP 自动发现；填写 IP 或主机名则直连探测，不包含路径与账号信息。</small>
      </label>

      <p class="modal-warn" v-if="busy"><UiIcon name="alert"/><span>同步进行中，暂不能修改设置。</span></p>
      <p class="modal-error" v-if="message">{{ message }}</p>
    </div>

    <footer class="modal-foot">
      <span class="kbd-hint"><kbd>Esc</kbd> 关闭 · <kbd>⌘</kbd><kbd>↵</kbd> 保存</span>
      <div>
        <button class="ghost" @click="$emit('close')">取消</button>
        <button id="save" class="primary" :disabled="busy || saving" @click="save"><UiIcon name="save"/>{{ saving ? '保存中' : '保存设置' }}</button>
      </div>
    </footer>
  </div>
</div>`,
}
