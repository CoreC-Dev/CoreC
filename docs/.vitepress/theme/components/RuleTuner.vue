<script setup lang="ts">
import { computed } from 'vue'
import { withBase } from 'vitepress'
import ChapterCue from './ChapterCue.vue'
import Icon from './SiteIcon.vue'
import { useChoice } from './homeMotion'

const actions = [
  { name: '转发', key: 'forward', icon: 'arrow', color: 'var(--blue)', result: '指定系统' },
  { name: '过滤', key: 'drop', icon: 'filter', color: 'var(--muted)', result: '停止外发' },
  { name: '变换', key: 'transform', icon: 'transform', color: 'var(--violet)', result: '数值与标签' },
  { name: '告警', key: 'alert', icon: 'alert', color: 'var(--amber)', result: '运维通知' },
  { name: '镜像', key: 'mirror', icon: 'split', color: 'var(--accent)', result: '多个目标' },
] as const
const cases = [
  {
    label: '只上传生产点位', keys: ['drop', 'forward'],
    result: '先拦下非生产组的点位，其余数据转发到云端。调试信号不占用上行带宽。',
    yaml: `rules:
  - name: drop-other
    match: "group != 'production'"
    action: drop
  - name: upload
    match: ALL
    action: forward
    target: cloud-mqtt`,
  },
  {
    label: '把电量换算成千瓦时', keys: ['transform'],
    result: '电表读到 1,250 Wh，除以 1,000 后，平台收到的数值是 1.25。点位也从 energy_wh 改名为 energy_kwh。',
    yaml: `rules:
  - name: wh-to-kwh
    match: "tag == 'energy_wh'"
    action: transform
    target: cloud-mqtt
    transform:
      expression: "value / 1000"
      tag-rename: energy_kwh`,
  },
  {
    label: '超温时通知运维，照常转发', keys: ['alert', 'forward'],
    result: '温度超过 95 °C 时通知运维，再继续匹配转发规则。无论是否超温，MES 都能接收温度数据。',
    yaml: `rules:
  - name: high-temp
    match: "tag == 'temperature' && value > 95"
    action: alert
    target: ops-notify
    continue: true
  - name: to-mes
    match: ALL
    action: forward
    target: mes-http`,
  },
  {
    label: '同时发给 MES 和云平台', keys: ['mirror'],
    result: '一个 CoreC 实例就能分两路发布：通过 HTTP 发给 MES，通过 MQTT 发往云平台。设备只需采集一次。',
    yaml: `rules:
  - name: fanout
    match: ALL
    action: mirror
    targets: [mes-http, cloud-mqtt]`,
  },
]
const { current: choice, choose } = useChoice(2)
const example = computed(() => cases[choice.value])
const active = (key: string) => example.value.keys.includes(key)
const arcs = actions.map((_, i) => {
  const end = 40 + i * 80
  const strand = (shift: number) => `M160 200 C252 ${200 + shift} 258 ${end - shift} 415 ${end}`
  return { end, path: strand(0), bundle: Array.from({ length: 13 }, (_, j) => strand((j - 6) * 8)) }
})
</script>

<template>
  <section class="chapter" id="rules" tabindex="-1" aria-labelledby="rules-title">
    <div class="sheet site-width routing">
    <header>
      <p class="site-kicker">规则引擎</p>
      <h2 class="site-title" id="rules-title">哪些数据要上传？<br>在现场就能决定。</h2>
      <p class="site-body">按设备、点位或数值范围筛选数据。规则按优先级匹配，同一条读数也能先告警、再转发。</p>
    </header>
    <div class="fan" aria-label="五种规则动作" role="group">
      <svg viewBox="0 0 415 400" preserveAspectRatio="none" aria-hidden="true" fill="none">
        <defs>
          <linearGradient id="rule-light"><stop stop-color="#7249f6" stop-opacity="0"/><stop offset=".5" stop-color="#6588f5"/><stop offset="1" stop-color="#09b8ba"/></linearGradient>
        </defs>
        <path v-for="n in 21" :key="n" :d="`M0 ${118+n*7.5} C50 ${25+n*16} 98 ${315-n*10} 160 200`" stroke="url(#rule-light)" opacity=".65"/>
        <path class="spark track incoming" pathLength="100" d="M0 200C50 201 98 205 160 200"/>
        <g v-for="(action,i) in actions" :key="action.key" :style="{ color: action.color }" :class="{ lit: active(action.key) }">
          <path v-for="strand in arcs[i].bundle" :key="strand" class="track" :d="strand" stroke-width=".85" opacity=".4"/>
          <path :d="arcs[i].path" class="track" stroke-width="1.5"/>
          <path v-if="active(action.key)" class="spark track" :d="arcs[i].path" pathLength="100"/>
        </g>
      </svg>
      <div class="prism" aria-hidden="true">
        <i v-for="i in 9" :key="i" :style="{ '--n': i - 5 }"/>
      </div>
      <div v-for="action in actions" :key="action.key" class="branch" :style="{ '--tone': action.color }" :class="{ lit: active(action.key) }">
        <i><Icon :name="action.icon"/></i>
        <strong>{{ action.name }}<small lang="en">{{ action.key }}</small></strong>
        <span>{{ action.result }}</span>
        <span v-if="active(action.key)" class="sr-only">当前示例使用</span>
      </div>
    </div>
    <div class="cases" role="group" aria-label="选择规则应用场景">
      <button v-for="(item,i) in cases" :key="item.label" type="button" v-bind="choose(i)">
        <Icon name="arrow"/>{{ item.label }}
      </button>
    </div>
    <div class="answer">
      <p role="status" aria-atomic="true"><span class="cc-change" :key="choice">{{ example.result }}</span></p>
      <details>
        <summary><Icon name="arrow"/>查看对应规则</summary>
        <pre><code :key="choice" class="cc-change">{{ example.yaml }}</code></pre>
        <p>独立的 YAML 片段，目标名称需与已配置的传输通道一致。</p>
      </details>
      <a class="section-link text-link" :href="withBase('/guide/rules.html')">了解规则引擎 <Icon name="arrow"/></a>
    </div>
    </div>
    <ChapterCue to="control" label="查看双向控制"/>
  </section>
</template>

<style scoped>
.routing {
  --fan-height: clamp(18rem, min(32vw, 46svh), 30rem);
  display: grid; grid-template-columns: 40% 55%; grid-template-areas: 'copy art' 'choices art'; grid-template-rows: max-content 1fr;
  justify-content: space-between; align-items: start; align-content: start;
  /* Center the closed composition; expanding the example only grows downwards. */
  padding-top: max(2.75svh, (var(--screen) - var(--bar) - var(--cue-height) - var(--fan-height) - 11rem) / 2);
}
header { grid-area: copy; }
h2 { font-size: clamp(1.85rem, min(3.4vw, 6svh), 3.45rem); }
.fan { grid-area: art; display: grid; grid-template-rows: repeat(5, 1fr); height: var(--fan-height); position: relative; }
.fan > svg { position: absolute; top: 0; width: 55%; height: 100%; overflow: visible; }
.fan g { opacity: .17; transition: opacity var(--settle) var(--ease); }
.fan g.lit { opacity: 1; }
.fan .spark { stroke-width: 4; animation-delay: .8s; }
.fan .incoming { color: var(--violet); animation-delay: -.18s; }
.prism { position: absolute; left: 21.2%; top: 50%; width: 12%; aspect-ratio: 1; translate: -50% -50%; }
.prism i { position: absolute; inset: 0; border-radius: 24%; transform: translateX(calc(var(--n) * 6%)) rotate(45deg); border: 1px solid #4686e4; background: linear-gradient(135deg, #4abaf634, #6660f51c); }
.prism i:last-child { background: linear-gradient(110deg, #607bfc, #28c8bd); border: 1px solid #ffffffa3; box-shadow: -8px 12px 44px #387fee55; }
.prism i:last-child::after { content: ''; position: absolute; inset: 36%; border-radius: 50%; background: white; box-shadow: 0 0 12px white; }
.branch { margin-left: 52%; display: grid; grid-template-columns: auto 1fr auto; gap: clamp(.55rem, 1.2vw, 1.2rem); align-items: center; position: relative; color: var(--body); }
.branch i { display: grid; place-items: center; width: clamp(2.35rem, 3.65vw, 3.6rem); aspect-ratio: 1; color: var(--tone); background: var(--paper); border: 1px solid var(--line); border-radius: 50%; transition: background-color var(--quick) var(--ease), color var(--quick) var(--ease), border-color var(--quick) var(--ease), scale var(--settle) var(--ease); scale: 1; }
.branch svg { width: 51%; height: 51%; }
.branch.lit { color: var(--ink); }
.lit i { background: var(--tone); color: var(--paper); border-color: transparent; scale: 1.1; }
.branch strong { font-size: clamp(1rem,1.35vw,1.32rem); font-weight: 540; line-height: 1.3; }
.branch small { display: block; margin-top: .24rem; color: var(--muted); text-transform: capitalize; font-size: .78em; font-weight: 450; }
.branch span { font-size: clamp(.85rem,1.12vw,1rem); }
.branch { transition: color var(--quick) var(--ease); }
.cases { grid-area: choices; display: grid; margin-top: clamp(1.65rem, 4svh, 4rem); }
.cases button { display: flex; align-items: center; gap: .85rem; min-height: clamp(3.1rem, 7svh, 4.4rem); border-bottom: 1px solid var(--line); font-size: clamp(.94rem,1.35vw,1.23rem); text-align: left; color: var(--body); position: relative; font-weight: 510; }
.cases button:first-child { border-top: 1px solid var(--line); }
.cases button:is(:hover,[aria-pressed=true]) { color: var(--accent); }
.cases svg { opacity: 0; translate: -.5rem; transition: opacity var(--quick) var(--ease), translate var(--settle) var(--ease); }
.cases button[aria-pressed=true] svg { opacity: 1; translate: 0; }
.answer { grid-area: art; margin-top: var(--fan-height); padding-top: 1.7svh; color: var(--body); line-height: 1.85; }
.answer > p { min-height: 3.7em; text-wrap: pretty; }
.answer details { margin-top: .7rem; }
.answer summary { display: flex; align-items: center; gap: .35rem; cursor: pointer; font-weight: 550; font-size: .95rem; width: fit-content; padding-block: .5rem; color: var(--ink); list-style: none; }
.answer summary::-webkit-details-marker { display: none; }
.answer summary svg { width: 1rem; color: var(--accent); transition: rotate var(--settle) var(--ease); }
.answer details[open] summary svg { rotate: 90deg; }
.answer summary:hover { color: var(--accent); }
.answer .cc-change { display: block; }
.answer pre { font-size: clamp(.8rem, 1vw, .95rem); line-height: 1.7; white-space: pre-wrap; overflow-wrap: anywhere; }
.answer code { margin-block: .75rem; padding: 1.25rem; border-radius: .85rem; background: var(--panel); border: 1px solid var(--line); color: var(--ink); min-height: calc(10lh + 2.5rem + 3px); }
@media (max-width: 400px) { .answer code { min-height: calc(12lh + 2.5rem + 2px); } }
.answer details p { font-size: .86rem; margin-bottom: .65rem; }
@media (prefers-reduced-motion: no-preference) {
  @supports (interpolate-size: allow-keywords) and selector(details::details-content) {
    details::details-content {
      interpolate-size: allow-keywords; overflow: clip; height: 0; opacity: 0;
      transition: height var(--settle) var(--ease), opacity var(--quick) var(--ease), content-visibility var(--settle) allow-discrete;
    }
    details[open]::details-content { height: auto; opacity: 1; }
  }
  .prism { animation: refract 3.6s ease-in-out infinite var(--clock, paused); }
  @keyframes refract { 50% { scale: 1.1; } }
  @supports (animation-timeline: view()) and (animation-range: entry) {
    .fan { view-timeline: --fan; }
    .fan > svg, .prism i { animation: spread var(--ease) both; animation-timeline: --fan; animation-range: entry 4% entry 83%; }
    .prism i { animation-name: turn; }
    @keyframes spread { from { opacity: .05; } }
    @keyframes turn { from { rotate: -90deg; scale: .55; } }
  }
}
@media (max-width: 990px) {
  .routing { grid-template-columns: 44% 53%; }
  .branch { margin-left: 46%; gap: .5rem; }
  .branch strong { font-size: .96rem; }
  .branch span { font-size: .78rem; }
  .fan > svg { width: 50%; }
  .prism { left: 19.3%; }
}
@media (max-width: 780px) {
  .routing { --fan-height: clamp(13rem, 26svh, 22rem); grid-template-columns: 100%; grid-template-rows: auto; grid-template-areas: 'copy' 'art' 'choices' 'result'; padding-top: max(1.35rem, (var(--screen) - var(--bar) - var(--cue-height) - var(--fan-height) - 29rem) / 2); }
  header p.site-body { font-size: .94rem; }
  .fan { margin-top: .95rem; }
  .branch { margin-left: 43%; }
  .branch i { width: 2rem; }
  .fan > svg { width: 46%; }
  .prism { left: 17.8%; width: 13%; }
  .cases { margin-top: 1rem; grid-template-columns: repeat(2, 1fr); column-gap: .7rem; }
  .cases button { min-height: 3.25rem; justify-content: center; font-size: clamp(.83rem,3.48vw,.97rem); text-wrap: balance; text-align: center; }
  .cases button:first-child { border-top: 0; }
  .cases button::after { content: ''; position: absolute; inset: auto 0 -1px; height: 2px; background: var(--accent); scale: 0 1; transition: scale var(--settle) var(--ease); }
  .cases button[aria-pressed=true]::after { scale: 1; }
  .cases svg { display: none; }
  .branch strong { font-size: .94rem; }
  .answer { grid-area: result; margin-top: 0; padding-top: .85rem; display: grid; }
  .answer > p { font-size: .94rem; min-height: 5.25em; line-height: 1.75; }
  .answer details, .answer .text-link { margin-top: .35rem; grid-area: 2 / 1; align-self: start; }
  .answer .text-link { justify-self: end; font-size: .9rem; }
}
@media (max-width: 360px) {
  .branch { margin-left: 37%; }
  .fan > svg { width: 41%; }
  .prism { left: 15.8%; }
}
</style>
