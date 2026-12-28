<script setup lang="ts">
import { computed, ref } from 'vue'
import { withBase } from 'vitepress'
import Icon from './SiteIcon.vue'

const scenarios = [
  { tab: '边缘采集', headline: '一台网关，接入整条产线。', description: '在设备旁部署一个 CoreC，直接采集 PLC、仪表和变频器，把结果送进生产系统。', hub: '边缘网关', source: '仪表', target: '生产系统' },
  { tab: '多站汇聚', headline: '多个车间，一个出口。', description: '各车间独立采集，厂区网关统一汇聚。企业平台只需对接网关，不必逐台访问现场设备。', hub: '厂区网关', source: '二车间', target: '企业平台' },
  { tab: '多级级联', headline: '边缘、厂区、区域，各有分工。', description: '边缘读设备，厂区过滤调试点位，区域中心集中告警。每个节点都能按自己的规则处理再转发。', hub: '厂区', source: '设备', target: '云平台' },
  { tab: '协议桥接', headline: '设备只发 MQTT，MES 只收 HTTP。', description: '不需要重写两端的接口。CoreC 可以不连 PLC，只订阅设备的 MQTT 消息，解析后通过 HTTP 推送给 MES。', hub: '协议网关', source: 'MQTT', target: 'HTTP · MES' },
  { tab: '双向级联', headline: '数据能上行，指令也能回到现场。', description: '平台不直连 PLC。配置 MQTT 命令中继后，厂区节点校验并转发签名指令，由边缘节点校验后执行写入。', hub: '厂区', source: 'PLC', target: '管理平台' },
]
const center = ref<HTMLElement>()
defineExpose({ center })
const selected = ref(1)
const scene = computed(() => scenarios[selected.value])
const multi = computed(() => selected.value === 1)
const branched = computed(() => selected.value < 2)
const cascade = computed(() => selected.value === 2)
const duplex = computed(() => selected.value === 4)
const leftRelay = computed(() => cascade.value || duplex.value)

// All layouts keep the same seven seats. Unused relays fold back into the middle.
const seats = computed(() => {
  const left = leftRelay.value ? 6 : 14
  const side = (top: boolean) => ({
    x: branched.value ? left : 50, y: branched.value ? (top ? 15 : 85) : 50,
    name: multi.value ? (top ? '一车间' : '三车间') : (top ? 'PLC' : '变频器'),
    core: multi.value, visible: branched.value,
  })
  return [side(true), side(false),
    { x: left, y: 50, name: scene.value.source, core: multi.value, visible: true },
    { x: leftRelay.value ? 27 : 50, y: 50, name: '边缘', core: true, visible: leftRelay.value },
    { x: cascade.value ? 73 : 50, y: 50, name: '区域', core: true, visible: cascade.value },
    { x: cascade.value ? 94 : 86, y: 50, name: scene.value.target, core: false, visible: true },
  ]
})
const wires = computed(() => seats.value.map(({ x, y, visible }, i) => {
  const from = i === 2 ? seats.value[3].x : i === 5 ? seats.value[4].x : 50
  const [a, b] = i < 4 ? [x, from] : [from, x]
  const row = duplex.value ? 165 : 180
  const start = i < 2 ? y * 3.6 : row
  const path = (offset: number) => `M${a * 10} ${start} C${a * 6 + b * 4} ${start + offset} ${a * 4 + b * 6} ${row - offset} ${b * 10} ${row}`
  return { visible, path: path(0), strands: [-32, -20, -10, 10, 20, 32].map(path), arrow: (a + b) / 2, height: (start + row) / 2 }
}))
</script>

<template>
  <section id="chain" tabindex="-1" aria-labelledby="chain-title">
    <header>
      <div><p class="site-kicker">链式核心</p><h2 id="chain-title" class="site-title">从一条产线，<br>到多座工厂。</h2></div>
      <p class="site-body">每个 CoreC 都能采集设备数据，也能接收其他节点的数据。让车间网关就地过滤，再把多条产线的结果汇到厂区或云端。</p>
    </header>
    <div class="topology" aria-hidden="true">
      <svg viewBox="0 0 1000 360" preserveAspectRatio="none" fill="none">
        <defs>
          <linearGradient id="chain-gradient" gradientUnits="userSpaceOnUse" x2="1000">
            <stop stop-color="#815af2"/><stop offset=".3" stop-color="#468cfa"/><stop offset=".65" stop-color="#00aac4"/><stop offset="1" stop-color="#1abc8b"/>
          </linearGradient>
        </defs>
        <g v-for="(wire, i) in wires" :key="i" :opacity="wire.visible ? 1 : 0" stroke="url(#chain-gradient)">
          <path v-for="(strand, j) in wire.strands" :key="j" :d="strand" opacity=".32" vector-effect="non-scaling-stroke"/>
          <path :d="wire.path" stroke-width="1.5" vector-effect="non-scaling-stroke"/>
          <path :d="wire.path" :key="selected" pathLength="100" class="spark" :style="{ animationDelay: i > 3 ? '.62s' : '.14s' }"/>
          <path v-if="i > 1" class="tip" :d="`M${wire.arrow * 10 - 6} ${wire.height - 7}l9 7-9 7`"/>
        </g>
        <g v-if="duplex" class="return">
          <path d="M860 195H60" class="track" stroke-width="1.8"/>
          <path d="M860 195H60" class="spark" pathLength="100"/>
          <path class="tip" d="M682 188l-9 7 9 7M394 188l-9 7 9 7M169 188l-9 7 9 7" stroke="currentColor"/>
        </g>
      </svg>
      <div v-for="(node, i) in seats" :key="i" class="seat" :class="{ hidden: !node.visible }" :style="{ transform: `translate(${node.x}%,${node.y}%)` }">
        <div class="symbol" :class="{ instance: node.core }">
          <img v-if="node.core" :src="withBase('/favicon.svg')" width="64" height="64" alt=""/>
          <Icon v-else :name="i === 5 ? 'cloud' : 'device'"/>
          <span>{{ node.name }}</span>
        </div>
      </div>
      <div ref="center" class="symbol chain-hub instance">
        <img :src="withBase('/favicon.svg')" width="100" height="100" alt=""/>
        <span>{{ scene.hub }}</span>
      </div>
      <div v-if="duplex" class="directions">数据上行 → <span>← 指令下行</span></div>
    </div>
    <div class="topology-choices" role="group" aria-label="切换组网场景">
      <button v-for="(item, i) in scenarios" :key="item.tab" type="button" :aria-pressed="selected === i" @click="selected = i">{{ item.tab }}</button>
    </div>
    <div class="story" role="status" aria-atomic="true">
      <div :key="selected"><h3>{{ scene.headline }}</h3><p>{{ scene.description }}</p></div>
    </div>
    <a class="section-link text-link" :href="withBase('/guide/chained-core.html')">探索链式核心 <Icon name="arrow"/></a>
  </section>
</template>

<style scoped>
#chain { text-align: center; padding-block: clamp(3rem, 6svh, 6rem) clamp(5rem, 8vw, 9rem); }
header { display: grid; grid-template-columns: 41% 39%; align-items: center; justify-content: space-between; text-align: left; }
.site-body { margin-top: 0; }
.topology { position: relative; height: clamp(19rem, min(26vw, 38svh), 25rem); margin: 1.5rem auto 2.5rem; width: min(100%, 75rem); isolation: isolate; }
.topology::before { content: ''; position: absolute; inset: -12% -5%; background: radial-gradient(circle, var(--muted) .7px, transparent .95px) center / 18px 18px; opacity: .24; mask-image: radial-gradient(ellipse, black 22%, transparent 72%); }
.topology > svg { position: absolute; inset: 0; width: 100%; height: 100%; color: var(--bright); }
.topology path { transition: d .8s var(--ease); }
.topology g { transition: opacity .5s; }
.tip { stroke-width: 2; stroke-linecap: round; stroke-linejoin: round; vector-effect: non-scaling-stroke; }
.return { color: var(--violet); }
.return .spark { animation-delay: .95s; }
.directions { position: absolute; inset: 8% 0 auto; font-size: .92rem; color: var(--accent); }
.directions span { color: var(--violet); margin-left: 2rem; }
.seat { position: absolute; inset: 0; transition: transform .8s var(--ease), opacity .6s; }
.hidden { opacity: 0; }
.symbol { display: grid; place-items: center; position: absolute; left: 0; top: 0; width: clamp(3.45rem, 5.5vw, 5rem); aspect-ratio: 1; translate: -50% -50%; border-radius: 50%; background: var(--paper); box-shadow: 0 0 0 1px var(--line); }
.symbol svg { width: 48%; height: 48%; color: var(--body); stroke-width: 1.4; }
.symbol img { width: 95%; height: auto; }
.symbol span { position: absolute; top: calc(100% + .65rem); width: max-content; font-weight: 530; font-size: clamp(.91rem, 1.22vw, 1.2rem); }
.instance { box-shadow: 0 0 0 1px #27b29d38, 0 0 0 .38rem #32c8b30a, 0 0 2.5rem #3bdfc426; }
.chain-hub { left: 50%; top: 50%; width: var(--brand-size); box-shadow: 0 0 0 1px #12bd923d, 0 0 0 .6rem #32c8b311, 0 0 0 1.3rem #32c8b309, 0 0 5rem #22c29030; }
.chain-hub img { width: 100%; }
.chain-hub span { top: calc(100% + 1.6rem); }
.topology-choices { display: flex; flex-wrap: wrap; justify-content: center; gap: .5rem clamp(.6rem, 2.45vw, 3rem); }
button { position: relative; padding: .7rem .4rem; font-size: clamp(.95rem, 1.22vw, 1.15rem); color: var(--muted); font-weight: 520; transition: color .35s; }
button[aria-pressed=true], button:hover { color: var(--ink); }
button::after { content: ''; position: absolute; inset: auto .4rem 0; height: 2px; background: var(--accent); scale: 0 1; transition: scale .46s var(--ease); }
button[aria-pressed=true]::after { scale: 1; }
.story { margin: 1.35rem auto .85rem; max-width: 39rem; }
.story h3 { font-size: clamp(1.35rem, 1.95vw, 1.85rem); font-weight: 575; letter-spacing: -.025em; text-wrap: balance; }
.story p { color: var(--body); line-height: 1.9; margin-top: .55rem; text-wrap: balance; min-height: 3.8em; }
@media (prefers-reduced-motion: no-preference) {
  .story > div { animation: settle .48s var(--ease); }
  @keyframes settle { from { opacity: .1; translate: 0 .6rem; } }
  @supports (animation-timeline: view()) and (animation-range: entry) {
    .topology { view-timeline: --branch; }
    .seat, .topology > svg { animation: branch var(--ease) both; animation-timeline: --branch; animation-range: entry 5% entry 85%; }
    .seat { animation-name: spread; transform-origin: 0 0; }
    @keyframes branch { from { scale: .08 .22; opacity: 0; } }
    @keyframes spread { from { translate: 50% 50%; scale: .01; } }
  }
}
@media (max-width: 740px) {
  #chain { padding-top: 5rem; }
  header { display: block; }
  .site-body { margin-top: 1rem; }
  .topology { --brand-size: clamp(2.85rem, 13vw, 4.6rem); margin-block: 1.7rem 2.4rem; height: clamp(15rem, 62vw, 18rem); }
  .symbol:not(.chain-hub) { width: clamp(2.2rem, 10vw, 3.5rem); }
  .symbol span { font-size: clamp(.75rem, 3.42vw, .93rem); top: calc(100% + .5rem); }
  .chain-hub span { top: calc(100% + 1.15rem); }
  .topology-choices { column-gap: 0; justify-content: space-between; }
  button { padding: .6rem 0; min-height: 2.75rem; font-size: clamp(.76rem, 3.58vw, .94rem); }
  button::after { inset-inline: .15rem; }
  .story { margin-top: 1.6rem; }
  .story p { font-size: .94rem; min-height: 5.7em; }
}
</style>
