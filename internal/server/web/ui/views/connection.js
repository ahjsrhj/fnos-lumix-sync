// Vue is loaded globally by index.html.
const { computed } = window.Vue
import UiIcon from '../icons.js'
import { pairingTone, pairingLabel } from '../core.js'

export default {
  name: 'ConnectionView',
  components: { UiIcon },
  props: { pairing: Object, config: Object, pendingSync: Boolean },
  emits: ['edit', 'pair', 'cancel', 'disconnect', 'logs'],
  setup(props) {
    const active = computed(() => ['discovering', 'pairing', 'awaiting_confirmation'].includes(props.pairing.state))
    const connected = computed(() => Boolean(props.pairing.paired || props.pairing.connected))
    const steps = computed(() => {
      const state = props.pairing.state
      const order = ['discovering', 'pairing', 'awaiting_confirmation']
      const index = props.pairing.paired ? 3 : order.indexOf(state)
      return [
        { title: '同一局域网', detail: '相机与 NAS 处于互通的局域网，路由器未开启组播隔离。', done: true },
        { title: '打开相机的连接页面', detail: '在相机菜单中进入「应用连接」，保持等待连接状态。', done: active.value || props.pairing.paired },
        { title: '启动配对并确认', detail: '在 NAS 上启动配对，随后在相机屏幕上确认连接。', done: props.pairing.paired, current: active.value },
        { title: '建立同步任务', detail: '配对成功后，指定目标目录并开始第一次同步。', done: false },
      ].map((step, i) => ({ ...step, index: i, current: step.current || (i === index && !props.pairing.paired) }))
    })
    const tone = computed(() => pairingTone(props.pairing))
    return { active, connected, steps, tone, pairingLabel }
  },
  template: `
<section class="page">
  <header class="page-head">
    <div class="page-head-copy">
      <h2>相机连接</h2>
      <p>首次使用需要配对一次。配对成功后，本进程内可直接开始同步。</p>
    </div>
    <div class="page-head-actions">
      <span class="badge" :class="tone === 'ok' ? 'badge-ok' : tone === 'busy' ? 'badge-warn' : tone === 'error' ? 'badge-alert' : 'badge-muted'">
        <i class="dot" :class="tone === 'ok' ? 'ok' : tone === 'busy' ? 'busy' : tone === 'error' ? 'off' : ''"></i>
        {{ pairingLabel(pairing) }}
      </span>
      <button class="btn btn-ghost btn-sm" @click="$emit('edit')"><UiIcon name="settings"/>连接设置</button>
      <button class="btn btn-ghost btn-sm" @click="$emit('logs')"><UiIcon name="server"/>查看详细日志</button>
    </div>
  </header>

  <div class="split">
    <section class="card">
      <header class="card-head">
        <div><h3>配对流程</h3><p>共 4 步 · 约需 1 分钟</p></div>
      </header>
      <div class="card-body">
        <ol class="flow">
          <li v-for="s in steps" :key="s.index" :class="{done: s.done, current: s.current}">
            <span class="no"><UiIcon v-if="s.done" name="check"/><template v-else>{{ s.index + 1 }}</template></span>
            <div><strong>{{ s.title }}</strong><small>{{ s.detail }}</small></div>
            <span class="st">{{ s.done ? '完成' : s.current ? '当前' : '待开始' }}</span>
          </li>
        </ol>

        <div class="note-grid">
          <div class="note"><UiIcon name="lock"/><div><strong>只读访问</strong><span>只读取相机文件，不删除、不移动、不改写相机上的照片和视频。</span></div></div>
          <div class="note"><UiIcon name="wifi"/><div><strong>连接范围</strong><span>配对会话仅保存在内存，进程重启后需重新配对。</span></div></div>
        </div>
      </div>
    </section>

    <aside class="card">
      <header class="card-head">
        <div><h3>当前相机</h3><p>连接状态与手动地址</p></div>
      </header>
      <div class="card-body">
        <div class="camera-tile" aria-hidden="true">
          <div class="cam">
            <span class="grip"></span><span class="hump"></span>
            <span class="lens"></span><span class="dial"></span><span class="lbl">LUMIX</span>
          </div>
        </div>

        <dl class="facts" style="margin-top:12px">
          <div><dt>识别型号</dt><dd>{{ pairing.camera || '未识别' }}</dd></div>
          <div><dt>配对状态</dt><dd>{{ pairing.paired ? '已配对' : '未配对' }}</dd></div>
          <div><dt>持续连接</dt><dd>{{ pairing.connected ? '在线（心跳监测）' : (pairing.paired ? '已断开' : '未连接') }}</dd></div>
          <div><dt>手动地址</dt><dd>{{ config.cameraAddress || '自动发现' }}</dd></div>
        </dl>

        <div style="margin-top:14px">
          <span class="field-label">开始前请确认</span>
          <ul class="checklist">
            <li><UiIcon name="check"/><span>相机已开机，与 NAS 处于同一局域网</span></li>
            <li><UiIcon name="check"/><span>相机菜单已打开「应用连接」并等待</span></li>
            <li><UiIcon name="check"/><span>局域网未开启组播隔离（或填写手动地址）</span></li>
          </ul>
        </div>

        <p class="tip" style="margin-top:14px"><UiIcon name="info"/><span>{{ pairing.message || '配对会话保存在内存中，进程重启后需重新配对。' }}</span></p>
        <p class="callout ok" v-if="pendingSync" style="margin-top:14px"><UiIcon name="clock"/><span>已记录同步任务；配对完成后将自动开始同步并显示进度。</span></p>

        <div class="hero-actions" style="margin-top:14px">
          <button v-if="active" class="btn btn-danger btn-lg btn-block" @click="$emit('cancel')"><UiIcon name="stop"/>取消配对</button>
          <template v-else>
            <button v-if="connected" class="btn btn-danger-ghost btn-lg btn-block" @click="$emit('disconnect')"><UiIcon name="disconnect"/>断开连接</button>
            <button class="btn btn-primary btn-lg btn-block" @click="$emit('pair')"><UiIcon name="connect"/>{{ pairing.paired ? '重新配对' : '启动配对' }}</button>
          </template>
        </div>
      </div>
    </aside>
  </div>
</section>`,
}
