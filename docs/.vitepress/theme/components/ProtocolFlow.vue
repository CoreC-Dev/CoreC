<script setup lang="ts">
import { nextTick, onMounted, onUnmounted, ref } from 'vue'
import { withBase } from 'vitepress'
import Icon from './SiteIcon.vue'
import ChainMap from './ChainMap.vue'

defineProps<{ trace: string }>()

type Port = { label: string; hint: string; text: string; code: string; link: string }
const groups: { title: string; entries: Port[] }[] = [
  { title: '南向 · 工业设备', entries: [
    { label: 'Modbus', link: '/config/drivers.html#modbus-tcp-modbus-tcp', hint: 'TCP · RTU · UDP · TLS', text: '用以太网连接 PLC 和变频器，或通过串口读取 RS-485 仪表。加密链路可使用 Modbus TCP over TLS。', code: 'type: modbus-tcp\nsettings: { host: 192.168.1.10, port: 502 }' },
    { label: 'Modbus RTU', link: '/config/drivers.html#modbus-rtu-over-tcp-modbus-rtuovertcp', hint: 'RTU over TCP · RTU over UDP', text: '现场仪表保留原来的 RTU 帧。通过串口网关接入以太网，按网关的封装方式选择 TCP 或 UDP。', code: 'type: modbus-rtuovertcp\nsettings: { host: 192.168.1.11, port: 502 }' },
    { label: 'Siemens S7', link: '/config/drivers.html#siemens-s7-s7', hint: '西门子 PLC', text: '按数据块、存储区或输入输出区地址接入 S7 控制器。这个点位从 DB1 的第一个字读取无符号整数。', code: 'type: s7\nsettings: { host: 192.168.1.12 }\ntags:\n  - name: count\n    address: DB1.DBW0\n    type: uint16' },
    { label: 'OPC UA', link: '/config/drivers.html#opc-ua-opcua', hint: 'OPC UA 服务器', text: '作为客户端连接设备或 SCADA 的 OPC UA 服务。用 NodeId 定位节点，按点位配置周期读取。', code: 'type: opcua\nsettings:\n  endpoint: opc.tcp://192.168.1.50:4840' },
  ] },
  { title: '北向 · 业务系统', entries: [
    { label: 'MQTT', link: '/config/transports.html#mqtt-mqtt', hint: '主题发布与订阅', text: '向物联网平台发布采集结果，也能订阅上游节点的主题，接收多个车间的数据。', code: 'type: mqtt\nsettings:\n  broker: tcp://broker:1883\n  data-topic: "edge/#"\n  parser: { type: default }' },
    { label: 'HTTP', link: '/config/transports.html#http-http', hint: 'HTTP Push · Webhook 接收', text: '把生产数据推送到 MES 的 HTTP 接口。启用入站 Webhook 并配置认证密钥后，还能接收其他系统的推送。', code: 'type: http\nsettings:\n  url: https://mes.example.com/telemetry' },
    { label: '告警通知', link: '/config/transports.html#notify-传输-告警通知', hint: 'Slack · Teams · Email · Webhook', text: '把通知通道设为告警规则的目标，异常时通知值班人员。可以配置通知模板和冷却时间。', code: 'type: notify\nsettings:\n  channel: slack\n  webhook-url: ${SLACK_WEBHOOK_URL}\n  cooldown: 5m' },
    { label: '控制面', link: '/api/overview.html#端点索引', hint: 'REST API · WebSocket', text: '业务应用通过 REST 接口管理配置、查询和读写点位，通过 WebSocket 订阅实时数据。控制面需要单独启用并配置认证。', code: 'global:\n  api:\n    listen: 127.0.0.1:6060\n    secret: ${COREC_API_SECRET}' },
  ] },
]
const detail = ref(groups[0].entries[0])
const dialog = ref<HTMLDialogElement>()
const highlight = ref(-1)
async function inspect(event: MouseEvent, port: Port) {
  if (!dialog.value?.showModal || event.metaKey || event.ctrlKey || event.altKey || event.shiftKey) return
  event.preventDefault()
  detail.value = port
  await nextTick()
  dialog.value?.showModal()
}

const inks = ['#8657ec', '#557af6', '#2496ef', '#009fc4', '#0ab4cc', '#00b39d', '#00b486', '#69ba6e']
// Each bundle converges on the same core; only the two ends depend on the row.
const routes = inks.map((ink, i) => {
  const x = i < 4 ? 0 : 1000
  const y = i % 4 * 100 + 50
  const strand = (t: number) => `M${x} ${y} C${x * .72 + 140} ${y + t * 17} ${x * .29 + 355} ${200 - t * 33} 500 200`
  return { ink, lines: Array.from({ length: 11 }, (_, j) => strand(j - 5)), axis: strand(0) }
})
const story = ref<HTMLElement>()
const intake = ref<HTMLElement>()
const hub = ref<HTMLElement>()
const relay = ref<InstanceType<typeof ChainMap>>()
const runway = ref<HTMLElement>()
let resize: ResizeObserver | undefined
onMounted(() => {
  if (!window.ResizeObserver || !CSS.supports('animation-range: exit-crossing 1px')) return
  const from = hub.value, to = relay.value?.center, root = story.value, first = intake.value, rail = runway.value
  if (!from || !to || !root || !first || !rail) return
  // The diagram centers and the section starts have different spacing after text reflows.
  resize = new ResizeObserver(() => {
    const base = first.getBoundingClientRect()
    const start = from.getBoundingClientRect(), end = to.getBoundingClientRect()
    const y = start.top + start.height / 2
    rail.style.top = `${y - base.top}px`
    rail.style.setProperty('--travel', `${end.top + end.height / 2 - y}px`)
    rail.style.setProperty('--distance', `${base.height}px`)
    root.classList.add('measured')
  })
  for (const el of [root, first, from, to, ...root.querySelectorAll('header')]) resize.observe(el)
})
onUnmounted(() => resize?.disconnect())
</script>

<template>
  <div ref="story" class="network-story site-width">
    <section id="engine" ref="intake" tabindex="-1" aria-labelledby="protocol-title">
      <header>
        <p class="site-kicker">协议接入</p>
        <h2 class="site-title" id="protocol-title">连接现场设备，<span>也接入你的系统。</span></h2>
      </header>
      <div class="atlas" :class="{ inspecting: highlight !== -1 }">
        <div v-for="(group, side) in groups" :key="group.title" class="ports" :class="side ? 'north' : 'south'">
          <h3>{{ group.title }}</h3>
          <a v-for="(item, i) in group.entries" :key="item.label" :href="withBase(item.link)" target="_self" aria-haspopup="dialog"
            @click="inspect($event, item)" @mouseenter="highlight = side * 4 + i" @mouseleave="highlight = -1"
            @focus="highlight = side * 4 + i" @blur="highlight = -1">
            <strong>{{ item.label }} <Icon name="external"/></strong><span>{{ item.hint }}</span>
          </a>
        </div>
        <div ref="hub" class="hub" aria-hidden="true">
          <svg viewBox="0 0 1000 400" preserveAspectRatio="none" class="loom" fill="none">
            <path class="chart-echo track" :d="trace" stroke-width="2"/>
            <g class="wires">
              <g v-for="(route, j) in routes" :key="route.ink" :style="{ color: route.ink }" :class="{ selected: highlight === j }">
                <path v-for="line in route.lines" :key="line" :d="line" class="track fiber"/>
                <path :d="route.axis" class="track axis"/>
                <path v-if="highlight === j" :d="route.axis" class="spark track" pathLength="100"/>
              </g>
            </g>
          </svg>
          <div class="corona">
            <svg viewBox="-160 -160 320 320" fill="none">
              <ellipse v-for="n in 36" :key="n" :rx="129 + 15 * Math.sin(n / 3)" :ry="89 + n * .7" :transform="`rotate(${n * 5})`" :stroke="inks[Math.floor((n - 1) / 4.5)]"/>
            </svg>
          </div>
          <img class="core-home" width="100" height="100" :src="withBase('/favicon.svg')" alt=""/>
        </div>
      </div>
      <div class="guides">
        <a class="section-link text-link" :href="withBase('/config/drivers.html')">南向驱动配置 <Icon name="arrow"/></a>
        <a class="section-link text-link" :href="withBase('/config/transports.html')">北向传输配置 <Icon name="arrow"/></a>
      </div>
    </section>
    <ChainMap ref="relay"/>
    <div class="runway" ref="runway" aria-hidden="true">
      <svg viewBox="-60 0 120 600" preserveAspectRatio="none" fill="none">
        <path v-for="n in 11" :key="n" class="track" :style="{ color: inks[n % inks.length] }" :d="`M0 0 C${(n - 6) * 27} 230 ${(6 - n) * 27} 370 0 600`"/>
      </svg>
      <img :src="withBase('/favicon.svg')" width="100" height="100" alt=""/>
    </div>
    <dialog ref="dialog" aria-labelledby="port-name" aria-describedby="port-description" closedby="any">
      <form method="dialog"><button type="submit" class="site-icon" aria-label="关闭详情" autofocus><Icon name="close"/></button></form>
      <h2 id="port-name">{{ detail.label }}</h2>
      <p id="port-description" class="site-body">{{ detail.text }}</p>
      <p class="example-label">配置片段</p>
      <pre><code>{{ detail.code }}</code></pre>
      <a class="section-link text-link" :href="withBase(detail.link)">查看完整参考 <Icon name="arrow"/></a>
    </dialog>
  </div>
</template>

<style scoped>
.network-story { position: relative; --brand-size: clamp(5rem, 8vw, 8.25rem); }
#engine { padding-block: clamp(4.25rem, 10svh, 8rem) clamp(2rem, 5vw, 6rem); }
header { text-align: center; }
.atlas, .guides { display: grid; grid-template-columns: 25% 50% 25%; }
.atlas { margin-top: clamp(5rem, 10svh, 7.5rem); }
.ports { display: grid; position: relative; grid-template-rows: repeat(4, 1fr); }
.ports h3 { position: absolute; bottom: calc(100% + .5em); color: var(--muted); font-size: .91rem; font-weight: 490; }
.north, .guides a:last-child { grid-column: 3; padding-left: 12%; }
.ports a { min-height: clamp(5.1rem, 10.1svh, 6.8rem); display: flex; flex-direction: column; justify-content: center; align-items: start; }
.north h3 { left: 12%; }
.ports a strong { display: inline-flex; align-items: center; gap: .46em; font-size: clamp(1.22rem, 1.85vw, 1.85rem); letter-spacing: -.03em; font-weight: 570; }
.ports a span { color: var(--body); font-size: clamp(.8rem, 1vw, 1rem); text-wrap: balance; }
.ports a svg { width: .68em; height: .68em; color: var(--muted); translate: 0; transition: translate .4s var(--ease); }
.ports a:is(:hover,:focus-visible), .ports a:is(:hover,:focus-visible) svg { color: var(--accent); }
.ports a:is(:hover,:focus-visible) svg { translate: .12em -.12em; }
.guides { margin-top: 1rem; justify-items: start; }
.guides a:last-child { padding: 0; margin-left: 12%; }
.hub { grid-area: 1 / 2; position: relative; display: grid; place-items: center; pointer-events: none; }
.loom { width: 100%; height: 100%; overflow: visible; position: absolute; }
.chart-echo { color: var(--bright); opacity: 0; }
.wires { transform-origin: center; }
.wires g { transition: opacity .45s var(--ease); }
.inspecting .wires g:not(.selected) { opacity: .15; }
.fiber { opacity: .36; stroke-width: .8; }
.axis { stroke-width: 1.2; }
.selected .axis { stroke-width: 2; }
.corona, .core-home { position: absolute; }
.corona { width: 50%; aspect-ratio: 1; border-radius: 50%; background: radial-gradient(closest-side, var(--paper) 44%, transparent 94%); }
.corona svg { opacity: .58; width: 100%; transition: rotate 1.1s var(--ease); rotate: 0deg; }
.inspecting .corona svg { rotate: 38deg; }
.core-home, .runway img { width: var(--brand-size); height: auto; }
.runway { display: none; }
@media (prefers-reduced-motion: no-preference) and (min-width: 981px) and (min-height: 680px) {
  @supports (animation-timeline: view()) and (animation-range: exit-crossing 1px) {
    .measured { view-timeline: --handoff; view-timeline-inset: var(--bar) 0; }
    .measured .runway {
      display: block; position: absolute; left: 50%; width: var(--brand-size); height: var(--travel); translate: -50% 0; pointer-events: none;
    }
    .runway svg, .runway img {
      position: absolute; width: 100%;
      animation: pass-core cubic-bezier(.34,.06,.66,.94) both;
      animation-timeline: --handoff;
      animation-range: exit-crossing 0px exit-crossing var(--distance);
    }
    .runway img { translate: 0 -50%; }
    .runway svg { height: 100%; animation-name: join; }
    @keyframes join { 0%, 100% { opacity: 0; } 40%, 60% { opacity: .32; } }
    @keyframes pass-core { from { transform: translateY(0); } to { transform: translateY(var(--travel)); } }
    .measured .core-home, .measured :deep(.chain-hub img) { visibility: hidden; }
  }
}
@media (prefers-reduced-motion: no-preference) {
  @supports (animation-timeline: view()) and (animation-range: entry) {
    .atlas { view-timeline: --intake; }
    .wires, .corona, .ports, .chart-echo { animation: gather linear both; animation-timeline: --intake; animation-range: entry 10% entry 85%; }
    .chart-echo { animation-name: release; }
    .ports { animation-name: ports; }
    .corona { animation-name: bloom; }
    @keyframes release { from { opacity: 0; } 23% { opacity: 1; } 55%, to { opacity: 0; scale: 1 .05; } }
    @keyframes gather { 0%, 21% { scale: .86 .02; opacity: 0; } 46% { opacity: 1; } }
    @keyframes ports { from { opacity: .28; translate: 0 1.2rem; } }
    @keyframes bloom { from { opacity: 0; scale: .4; rotate: -54deg; } }
  }
}
dialog { color: var(--ink); margin: auto; padding: clamp(1.4rem,4vw,2.75rem); border-radius: 1.4rem; border: 1px solid var(--line); background: var(--paper); width: min(90%, 32rem); max-height: 86dvh; box-shadow: 0 1rem 7rem #0002; }
dialog:modal { overscroll-behavior: contain; }
dialog::backdrop { background: #07122570; backdrop-filter: blur(7px); overflow: hidden; overscroll-behavior: contain; }
dialog form { position: sticky; top: 0; height: 0; z-index: 1; }
dialog button { position: absolute; top: -.5rem; right: -.5rem; background: var(--paper); }
dialog h2 { padding-right: 2rem; font-size: 1.7rem; line-height: 1.4; font-weight: 590; }
dialog .site-body { font-size: 1rem; margin-top: 1rem; }
.example-label { margin-top: 1.5rem; font-size: .85rem; color: var(--muted); }
pre { font-size: .84rem; line-height: 1.8; margin-block: .5rem .8rem; padding: .9rem; border: 1px solid var(--line); border-radius: .75rem; background: var(--panel); white-space: pre-wrap; overflow-wrap: anywhere; }
@media (prefers-reduced-motion: no-preference) {
  dialog[open] { animation: open-detail .32s var(--ease); }
  @keyframes open-detail { from { opacity: 0; transform: translateY(.65rem) scale(.98); } }
}
@media (max-width: 980px) {
  .atlas, .guides { grid-template-columns: 29% 40% 31%; }
  .north { padding-left: 8%; }
  .north h3 { left: 8%; }
  .guides a:last-child { margin-left: 8%; }
  .corona { width: 65%; }
}
@media (max-width: 740px) {
  #engine { padding-block: 4rem 0; }
  .site-title span { display: block; }
  .atlas { display: flex; flex-direction: column; margin-top: 2.1rem; align-items: stretch; }
  .ports { grid-template-columns: 1fr 1fr; grid-template-rows: auto; gap: .6rem 1rem; padding: 0; }
  .ports h3 { position: static; grid-column: 1 / -1; font-size: .83rem; padding-bottom: .55rem; border-bottom: 1px solid var(--line); }
  .ports a { min-height: 3.5rem; justify-content: start; }
  .ports a strong { font-size: clamp(1rem, 4.55vw, 1.22rem); gap: .25em; }
  .ports a span { font-size: clamp(.74rem, 3.12vw, .88rem); }
  .north { order: 2; }
  .hub { height: clamp(9.5rem, 45vw, 13rem); margin-block: .75rem; }
  .corona { width: min(50%, 13rem); }
  .guides { display: flex; gap: .5rem; justify-content: space-between; margin-top: 1.25rem; }
  .guides a:last-child { margin-left: 0; }
  .guides a { font-size: .86rem; gap: .4rem; }
}
</style>
