// Vue is loaded globally by index.html.
const { computed } = window.Vue
import UiIcon from '../icons.js'
import { pairingTone, pairingLabel } from '../core.js'

export default {
  name: 'ConnectionView',
  components: { UiIcon },
  props: { pairing: Object, config: Object },
  emits: ['edit', 'pair', 'cancel'],
  setup(props) {
    const active = computed(() => ['discovering', 'pairing', 'awaiting_confirmation'].includes(props.pairing.state))
    const steps = computed(() => {
      const state = props.pairing.state
      const order = ['discovering', 'pairing', 'awaiting_confirmation']
      const index = props.pairing.paired ? 3 : order.indexOf(state)
      return [
        { title: '同一局域网', detail: '相机与 NAS 处于互通的局域网，组播没有被隔离。', done: true },
        { title: '打开相机的连接页面', detail: '在相机菜单中进入应用连接，保持等待连接状态。', done: active.value || props.pairing.paired },
        { title: '启动配对并确认', detail: '在 NAS 上启动配对，随后在相机屏幕上确认连接。', done: props.pairing.paired, current: active.value },
        { title: '建立同步任务', detail: '配对成功后，指定目标目录并开始第一次同步。', done: false },
      ].map((step, i) => ({ ...step, index: i, current: step.current || (i === index && !props.pairing.paired) }))
    })
    return { active, steps, pairingTone, pairingLabel }
  },
  template: `
<section class="page">
  <header class="page-head">
    <div class="page-head-copy">
      <span class="kicker">PAIRING</span>
      <h2>相机连接</h2>
      <p>首次使用需要配对一次。配对成功后，本进程内可直接开始同步。</p>
    </div>
    <div class="page-state" :class="'tone-' + pairingTone(pairing)">
      <span class="pulse"><i/></span>
      <div><small>{{ active ? '进行中' : '当前状态' }}</small><strong>{{ pairingLabel(pairing) }}</strong></div>
    </div>
  </header>

  <div class="split">
    <section class="panel">
      <div class="step-flow">
        <div class="step-flow-head"><strong>配对流程</strong><span>共 4 步 · 约需 1 分钟</span></div>
        <ol class="steps">
          <li v-for="s in steps" :key="s.index" :class="{done: s.done, current: s.current}">
            <span class="step-no">{{ s.done ? '✓' : String(s.index + 1).padStart(2, '0') }}</span>
            <div><strong>{{ s.title }}</strong><small>{{ s.detail }}</small></div>
            <span class="step-state">{{ s.done ? '完成' : s.current ? '当前' : '待开始' }}</span>
          </li>
        </ol>
      </div>
      <div class="note-grid">
        <div class="note-band"><UiIcon name="lock"/><div><strong>只读访问</strong><span>只读取相机文件，不删除、不移动、不改写相机上的照片。</span></div></div>
        <div class="note-band soft"><UiIcon name="wifi"/><div><strong>连接范围</strong><span>配对会话仅保存在内存，进程重启后需重新配对；自动重连尚未接入。</span></div></div>
      </div>
    </section>

    <aside class="panel aside-conn">
      <div class="cam-tile" aria-hidden="true">
        <div class="cam-body small">
          <span class="cam-grip"></span><span class="cam-hump"></span>
          <div class="cam-lens"><span class="lens-ring"></span><i class="lens-1"></i><i class="lens-2"></i><i class="lens-glint"></i></div>
          <span class="cam-dial"></span>
        </div>
      </div>
      <dl class="facts tight">
        <div><dt>识别型号</dt><dd>{{ pairing.camera || '未识别' }}</dd></div>
        <div><dt>配对</dt><dd>{{ pairing.paired ? '已配对' : '未配对' }}</dd></div>
        <div><dt>持续连接</dt><dd>{{ pairing.connected ? '在线（心跳监测）' : (pairing.paired ? '已断开' : '未连接') }}</dd></div>
        <div><dt>手动地址</dt><dd>{{ config.cameraAddress || '自动发现' }}</dd></div>
      </dl>
      <div class="check-block">
        <span class="check-title">开始前请确认</span>
        <ul class="check-chips">
          <li><UiIcon name="wifi"/><span>相机已开机，与 NAS 同一局域网</span></li>
          <li><UiIcon name="camera"/><span>相机菜单打开「应用连接」并等待</span></li>
          <li><UiIcon name="shield"/><span>局域网未开启组播隔离（或填写手动地址）</span></li>
        </ul>
      </div>
      <p class="tip compact"><UiIcon name="alert"/><span>{{ pairing.message || '配对会话保存在内存中，进程重启后需重新配对。' }}</span></p>
      <div class="panel-actions">
        <button v-if="active" class="primary danger" @click="$emit('cancel')"><UiIcon name="stop"/>取消配对</button>
        <button v-else class="primary" @click="$emit('pair')"><UiIcon name="connect"/>{{ pairing.paired ? '重新配对' : '启动配对' }}</button>
        <button class="ghost" @click="$emit('edit')"><UiIcon name="settings"/>连接设置</button>
      </div>
    </aside>
  </div>
</section>`,
}
