<script setup lang="ts">
import { computed, ref } from 'vue'
import { withBase } from 'vitepress'
import Icon from './SiteIcon.vue'

const props = defineProps<{
  sample: { tag: string; time: string; value: number; unit: string }
  index: number
}>()
const protocols = [
  { name: 'Modbus', source: 'Modbus TCP · 保持寄存器', addresses: ['40001', '40002', '40003'], scale: .1 },
  { name: 'Siemens S7', source: '数据块', addresses: ['DB1.DBW0', 'DB1.DBW2', 'DB1.DBW4'], scale: .1 },
  { name: 'OPC UA', source: 'NodeId', addresses: ['ns=2;s=Line.Temperature', 'ns=2;s=Line.Pressure', 'ns=2;s=Line.Speed'], scale: 1 },
]
const selected = ref(0)
const protocol = computed(() => protocols[selected.value])
const raw = computed(() => protocol.value.scale === 1 ? props.sample.value : Math.round(props.sample.value * 10))
const stations = ['车间采集', '厂区网关', '区域中心']
const station = ref(1)
const route = computed(() => [
  `从 ${protocol.value.name} 读取 ${props.sample.tag}，换算后发布到 MQTT 主题 edgeA/PLC-01/${props.sample.tag}。`,
  '订阅 MQTT 主题 edgeA/#，汇集车间读数，按规则用 HTTP 发往区域中心。',
  '在 /ingest 接收 HTTP 推送，解析后重新匹配规则，再通过 MQTT 发往云端。',
][station.value])

// Three interleaved sets of contours separate into one orbit per CoreC instance.
const inks = ['#8061fa', '#129ceb', '#00bf98']
const contours = Array.from({ length: 16 }, (_, i) => i / 15)
</script>

<template>
  <div class="flow site-width">
    <section id="engine" class="intake" tabindex="-1" aria-labelledby="protocol-title" aria-describedby="protocol-reading">
      <h2 class="site-title" id="protocol-title">不同的协议，<br>同一个读数。</h2>
      <p class="site-body">换个协议读 PLC-01。地址和原始值可以不同，按点位配置换算后，仍是控制台上的那个数。</p>
      <div class="switches" role="group" aria-label="模拟采集协议" :style="{ '--index': selected }">
        <button v-for="(item, i) in protocols" :key="item.name" type="button" :aria-pressed="i === selected" @click="selected = i">{{ item.name }}</button>
      </div>
      <div class="details" role="status" aria-atomic="true">
        <p>{{ protocol.source }} <code>{{ protocol.addresses[index] }}</code></p>
        <p>原始值 <b>{{ raw }}</b> × {{ protocol.scale }} = <b>{{ sample.value }} {{ sample.unit }}</b></p>
      </div>
      <a class="text-link" :href="withBase('/config/drivers.html')">查看驱动与地址格式 <Icon name="arrow"/></a>
    </section>

    <section id="chain" tabindex="-1" aria-labelledby="chain-title" aria-describedby="relay-reading">
      <h2 class="site-title" id="chain-title">从车间到区域，<br>让 CoreC 接力。</h2>
      <p class="site-body">三个 CoreC 实例串成一条链。下游可以直接接收上游的数据，不必再连一次 PLC。</p>
      <div class="switches" role="group" aria-label="查看链式核心节点" :style="{ '--index': station }">
        <button v-for="(name, i) in stations" :key="name" type="button" :aria-pressed="i === station" @click="station = i">{{ name }}</button>
      </div>
      <p class="details" role="status" aria-atomic="true">{{ route }}</p>
      <a class="text-link" :href="withBase('/guide/chained-core.html')">查看链式核心配置 <Icon name="arrow"/></a>
    </section>

    <div class="art">
      <div class="reading">
        <div class="orbit" v-for="(ink, i) in inks" :key="ink" :style="{ '--side': i - 1 }" aria-hidden="true">
          <svg viewBox="-250 -250 500 500" fill="none" :stroke="ink" :style="{ rotate: `${i * 60 + selected * 47}deg` }">
            <ellipse v-for="t in contours" :key="t" :rx="216 - t * 33" :ry="143 + t * 44"
              :style="{ rotate: `${t * (selected === 1 ? -122 : 79) + i * selected * 21}deg` }"
              :stroke-width=".85 + t * .75" :opacity=".42 + t * .38"/>
          </svg>
        </div>
        <div class="dial" id="protocol-reading">
          <span>PLC-01 / {{ sample.tag }}</span>
          <strong>{{ sample.value }} <small>{{ sample.unit }}</small></strong>
          <span>模拟采集 · {{ sample.time }}</span>
        </div>
      </div>
      <div class="nodes">
        <div class="network">
          <template v-for="(name, i) in stations" :key="name">
            <div class="node" :class="{ current: i === station }" :style="{ '--ink-node': inks[i] }">
              <img :src="withBase('/favicon.svg')" alt="CoreC" width="80" height="80"/>
              <span>{{ name }}</span>
            </div>
            <div v-if="i < 2" class="hop">
              <span>{{ i === 0 ? 'MQTT' : 'HTTP' }}</span>
              <svg viewBox="0 0 100 60" preserveAspectRatio="none" aria-hidden="true">
                <path v-for="t in contours" :key="t" :d="`M0 30 C26 ${88*t-14} 72 ${74-88*t} 100 30`"/>
                <path class="pulse" :key="station" pathLength="100" d="M0 30H100"/>
              </svg>
              <Icon name="arrow"/>
            </div>
          </template>
        </div>
        <p id="relay-reading">模拟 · {{ sample.time }} <b>{{ sample.tag }} · {{ sample.value }} {{ sample.unit }}</b></p>
      </div>
    </div>
  </div>
</template>

<style scoped>
.flow {
  display: grid; grid-template-columns: 39% 56%; justify-content: space-between;
  grid-template-areas: 'intro ring' 'chain nodes'; border-top: 1px solid var(--line);
}
.intake { grid-area: intro; }
#chain { grid-area: chain; }
section { display: flex; flex-direction: column; align-items: start; justify-content: center; padding-block: clamp(5rem, 9vw, 10rem); }
section > * { max-width: 100%; }
.switches {
  margin-block: 1.8rem 1.25rem; width: min(100%, 25rem); position: relative; display: grid;
  grid-template-columns: repeat(3, 1fr); background: var(--panel); box-shadow: 0 0 0 1px var(--line); border-radius: 2rem; padding: 4px;
}
.switches::before {
  position: absolute; content: ''; inset: 4px auto 4px 4px; width: calc((100% - 8px) / 3); background: var(--ink);
  border-radius: 2rem; translate: calc(100% * var(--index)) 0; transition: translate .46s var(--ease);
}
.switches button { z-index: 1; min-height: 2.7rem; border-radius: 2rem; font-size: clamp(.82rem, 1.1vw, .97rem); font-weight: 540; transition: color .28s; }
.switches button:hover { color: var(--accent); }
.switches button[aria-pressed=true] { color: var(--paper); }
.switches button:focus-visible { outline-color: var(--accent); }
#chain .details { min-height: 5.7em; }
.details { line-height: 1.9; font-size: .96rem; color: var(--body); min-height: 3.8em; overflow-wrap: anywhere; }
.details b, .details code, .nodes b { color: var(--ink); font-weight: 560; }
.details code { font-size: .94em; margin-left: .35em; }
.text-link { margin-top: 1rem; color: var(--accent); }
.art { display: contents; }
.reading, .nodes { display: grid; place-items: center; align-self: center; width: 100%; aspect-ratio: 1.32; position: relative; font-variant-numeric: tabular-nums; }
.reading { grid-area: ring; }
.orbit, .dial { grid-area: 1 / 1; }
.orbit { position: absolute; width: 100%; pointer-events: none; }
.orbit svg { display: block; width: 78%; margin: auto; transition: rotate 1.2s var(--ease); }
.orbit ellipse { transition: rotate 1s var(--ease); }
.orbit::before {
  content: ''; position: absolute; inset: -16% 0; border-radius: 50%; opacity: .65;
  background: radial-gradient(closest-side, transparent 35%, #77e5ff13 53%, #6a98ff0d 62%, transparent 93%);
}
.dial { text-align: center; color: var(--muted); font-size: clamp(.8rem, 1.05vw, 1rem); }
.dial strong { display: block; margin: .18em 0; color: var(--ink); font-size: clamp(2.5rem, 4.1vw, 4.2rem); letter-spacing: -.055em; line-height: 1.2; font-weight: 565; }
.dial small { font-size: .42em; letter-spacing: -.018em; font-weight: 500; }
.nodes { grid-area: nodes; color: var(--body); }
.network { display: grid; grid-template-columns: repeat(5, 1fr); width: 100%; align-items: center; }
.node { width: 100%; aspect-ratio: 1; position: relative; display: grid; place-items: center; }
.node::before { content: ''; position: absolute; inset: 0; border-radius: 50%; border: 1px solid var(--ink-node); box-shadow: inset 0 0 2rem color-mix(in srgb, var(--ink-node) 17%, transparent); opacity: .45; transition: opacity .5s; }
.node img { width: 48%; transition: scale .45s var(--ease); }
.current img { scale: 1.23; }
.current::before { opacity: 1; }
.node span, .hop span { position: absolute; white-space: nowrap; font-size: clamp(.84rem, 1.12vw, 1.125rem); font-weight: 520; }
.node span { top: 112%; }
.current span { font-weight: 680; color: var(--accent); }
.hop { position: relative; display: grid; place-items: center; color: #5981ec; }
.hop:nth-child(4) { color: var(--bright); }
.hop span { bottom: 92%; color: var(--muted); font-size: clamp(.75rem, .98vw, .94rem); }
.hop svg:first-of-type { width: 100%; fill: none; stroke: currentColor; stroke-width: 1; stroke-opacity: .4; }
.hop svg:last-child { position: absolute; width: 1.15rem; right: 0; }
.nodes p { position: absolute; top: 84%; display: flex; gap: 1em; font-size: .925rem; color: var(--muted); }
.pulse { stroke-width: 2; stroke-opacity: .8; }
@media (prefers-reduced-motion: no-preference) {
  .pulse { animation: send .85s var(--ease) both; stroke-dasharray: 16 100; }
  .hop:nth-child(4) .pulse { animation-delay: .36s; }
}
@keyframes send { from { stroke-dashoffset: 16; } to { stroke-dashoffset: -100; } }

/* One pinned drawing spans both chapters. Without a view timeline each gets its own illustration. */
@supports (animation-timeline: view()) and (animation-range: contain 10%) {
  @media (prefers-reduced-motion: no-preference) {
    .reading { view-timeline: --ring; view-timeline-inset: 4.25rem 0; }
    .orbit svg { animation: wind var(--ease) both; animation-timeline: --ring; animation-range: entry 0% entry 86%; }
    .nodes { view-timeline: --nodes; }
    .network { animation: link var(--ease) both; animation-timeline: --nodes; animation-range: entry 10% entry 85%; }
  }
  @media (prefers-reduced-motion: no-preference) and (min-width: 741px) and (min-height: 660px) {
    .flow { --screen: calc(100svh - 4.25rem); view-timeline: --flow; view-timeline-inset: 4.25rem 0; }
    section { min-height: var(--screen); padding-block: 4rem; }
    .art { grid-area: 1 / 2 / 3 / 3; display: grid; align-self: start; position: sticky; top: 4.25rem; height: var(--screen); align-items: center; }
    .reading, .nodes { grid-area: 1 / 1; width: min(100%, var(--screen) * 1.24); justify-self: center; }
    .orbit, .dial, .nodes {
      animation: split var(--ease) both; animation-timeline: --flow; animation-range: contain 20% contain 82%;
    }
    .dial { animation-name: shrink; animation-range: contain 12% contain 42%; }
    .nodes { animation-name: connect; animation-range: contain 45% contain 81%; }
    .orbit svg { animation-timeline: --flow; animation-range: entry 6% entry 88%; }
    .network { animation: none; }
    .node::before { border: 0; }
    .hop::before {
      content: ''; position: absolute; left: 0; width: 100%; height: 5px; border-radius: 100%;
      background: linear-gradient(90deg, transparent 38%, currentColor 50%, transparent 62%);
      animation: relay linear both; animation-timeline: --flow; animation-range: contain 52% contain 76%;
    }
    .hop:nth-child(4)::before { animation-range: contain 71% contain 95%; }
  }
  @media (prefers-reduced-motion: no-preference) and (max-width: 740px) {
    .orbit, .dial { animation: split var(--ease) both; animation-timeline: --ring; animation-range: exit -30% exit 40%; }
    .dial { animation-name: shrink; animation-range: exit -30% exit 0%; }
  }
}
@keyframes wind { from { transform: perspective(900px) rotateX(68deg) rotateZ(-115deg) scale(.64); opacity: .05; } }
@keyframes link { from { opacity: .25; transform: scaleX(.65); } }
@keyframes relay { from { translate: -50% 0; opacity: 0; } 25%, 75% { opacity: 1; } to { translate: 50% 0; opacity: 0; } }
@keyframes split { to { transform: translateX(calc(40% * var(--side))) scale(var(--shrink, .3)) rotate(120deg); opacity: .84; } }
@keyframes shrink { to { scale: .6; opacity: 0; } }
@keyframes connect { from { opacity: 0; scale: .79; } }
@media (max-width: 900px) {
  .flow { grid-template-columns: 46% 51%; }
  .orbit { --shrink: .25; }
  .orbit svg { width: 96%; }
  .dial { font-size: .72rem; }
  .dial strong { font-size: 2rem; }
  .nodes p { font-size: .8rem; }
  .details { font-size: .895rem; }
}
@media (max-width: 740px) {
  .flow { grid-template-columns: 100%; grid-template-areas: 'intro' 'ring' 'chain' 'nodes'; }
  section { padding: 4rem 0 1rem; }
  .details { min-height: 3.8em; }
  .switches { margin-block: 1.4rem 1rem; }
  .text-link { margin-top: .4rem; }
  .nodes, .reading { max-width: 28rem; justify-self: center; }
  .reading { aspect-ratio: 1.06; }
  .dial strong { font-size: clamp(1.8rem, 8.5vw, 2.5rem); }
  .nodes { margin-bottom: 3.5rem; }
  .node span { font-size: .8rem; }
  .hop span { font-size: .68rem; }
}
@media (max-width: 355px) {
  .switches button { font-size: .74rem; }
  .dial { font-size: .645rem; }
  .nodes p { font-size: .74rem; gap: .6em; }
  .details { font-size: .81rem; }
}
</style>
