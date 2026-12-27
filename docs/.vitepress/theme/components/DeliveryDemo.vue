<script setup lang="ts">
import { computed, ref } from 'vue'
import { withBase } from 'vitepress'
import Icon from './SiteIcon.vue'

defineProps<{ tag: string; time: string; value: number; unit: string }>()

const scenarios = [
  {
    label: '正常发送', target: 'primary', result: '主站已接收',
    text: '厂区网关把这条模拟读数发往区域中心的 HTTP 主站。主站确认收到，备站就不用接手。',
  },
  {
    label: '主站离线', target: 'backup', result: '备站已接收',
    text: '主站没有回应。按这里的配置，CoreC 重试一次，仍未确认的读数再发给备站。',
  },
  {
    label: '双站离线', target: 'disk', result: '已写入磁盘，等待补发',
    text: '两个站都没回应。这次启用了离线缓冲，读数先留在本地。缓冲有上限，满了会淘汰旧批次。',
  },
  {
    label: '主站恢复', target: 'primary', replay: true, result: '主站已收到补发',
    text: 'CoreC 从磁盘取回读数，带着原来的采集时间补发给主站。如果之前丢的是回执，接收端还需要去重。',
  },
]
const receivers = [
  { id: 'primary', label: 'HTTP 主站', path: 'M0 100C48 100 44 20 100 20' },
  { id: 'backup', label: 'HTTP 备站', path: 'M0 100H100' },
  { id: 'disk', label: '本地磁盘', path: 'M0 100C48 100 44 180 100 180' },
]
const step = ref(0)
const scene = computed(() => scenarios[step.value])
const destination = computed(() => receivers.find(({ id }) => id === scene.value.target)!)
</script>

<template>
  <section class="delivery" aria-labelledby="delivery-title">
    <div class="site-width drill">
      <h2 id="delivery-title" class="site-title">断网时，这条数据去哪了？</h2>
      <div class="scenario-options" role="group" aria-label="模拟 HTTP 链路" :style="{ '--step': step }">
        <button v-for="(item, i) in scenarios" :key="item.label" type="button" :aria-pressed="step === i" @click="step = i">{{ item.label }}</button>
      </div>
      <div class="route" :class="{ replay: scene.replay }">
        <div class="sample">
          <span>PLC-01<span class="point-name"> / {{ tag }}</span></span>
          <strong>{{ value }} <small>{{ unit }}</small></strong>
          <span>模拟采集<span class="sample-time">{{ time }}</span></span>
        </div>
        <svg class="inbound" viewBox="0 0 100 200" preserveAspectRatio="none" aria-hidden="true">
          <defs>
            <linearGradient id="cable" gradientUnits="userSpaceOnUse" x2="100">
              <stop stop-color="#9880ff"/><stop offset=".5" stop-color="#59baff"/><stop offset="1" stop-color="#50e7d5"/>
            </linearGradient>
          </defs>
          <path v-for="i in 17" :key="i" :d="`M0 100 C30 ${30 + i*8} 65 ${172-i*8} 100 100`" stroke="url(#cable)"/>
          <path v-if="!scene.replay" :key="step" class="packet" d="M0 100H100" pathLength="100"/>
        </svg>
        <div class="processor"><img :src="withBase('/favicon.svg')" alt="CoreC" width="88" height="88"/></div>
        <svg class="outbound" viewBox="0 0 100 200" preserveAspectRatio="none" aria-hidden="true">
          <path v-for="node in receivers" :key="node.id" :d="node.path" :class="{ lit: node.id === scene.target || (scene.replay && node.id === 'disk') }"/>
          <path v-if="scene.replay" class="packet back" :d="receivers[2].path" pathLength="100"/>
          <path :key="step" class="packet send" :d="destination.path" pathLength="100"/>
        </svg>
        <div class="receivers">
          <div v-for="node in receivers" :key="node.id" :class="{ active: node.id === scene.target, source: scene.replay && node.id === 'disk' }">
            <Icon :name="node.id === 'disk' ? 'disk' : 'cloud'"/>{{ node.label }}
          </div>
        </div>
      </div>
      <div class="explain" role="status" aria-atomic="true">
        <strong>{{ scene.result }}</strong>
        <p>{{ scene.text }}</p>
      </div>
      <a class="text-link" :href="withBase('/architecture/dataflow.html')">查看数据流图 <Icon name="arrow"/></a>
    </div>
  </section>
</template>

<style scoped>
.delivery {
  background: radial-gradient(ellipse 42% 43% at 45% 51%, #153141, transparent), #080f19;
  color: #f8fafc; text-align: center; position: relative; isolation: isolate;
}
.delivery::before {
  content: ''; position: absolute; inset: 0; z-index: -1;
  background: radial-gradient(circle, #c7e8ff4f .8px, transparent 1px) center / 18px 18px;
  mask-image: radial-gradient(ellipse 60% 33% at 46% 50%, black, transparent);
}
.drill { padding-block: clamp(4.8rem, 7.5vw, 8rem); }
.scenario-options {
  --pad: 5px; max-width: 32rem; margin: 2rem auto 0;
  display: grid; grid-template-columns: repeat(4, 1fr); position: relative;
  padding: var(--pad); border-radius: 100px; background: #192430;
}
.scenario-options::before {
  content: ''; position: absolute; inset: var(--pad) auto var(--pad) var(--pad);
  width: calc((100% - 2 * var(--pad)) / 4); border-radius: inherit; background: #f2f7fc;
  transform: translateX(calc(100% * var(--step))); transition: transform .48s var(--ease);
}
.scenario-options button { position: relative; border-radius: inherit; color: #c6d0dc; font-size: .95rem; min-height: 44px; font-weight: 510; transition: color .3s; }
.scenario-options button:hover { color: white; }
.scenario-options button[aria-pressed=true] { color: #0b1620; }
.delivery :focus-visible { outline-color: #70f2d3; }
.route {
  display: grid; grid-template-columns: max-content 1fr auto 1.38fr max-content; grid-template-rows: 100%;
  align-items: center; max-width: 62rem; height: clamp(12rem, 16vw, 16rem); margin: 3rem auto;
}
.sample { text-align: left; font-size: .9rem; color: #b0c7db; font-variant-numeric: tabular-nums; padding-right: 1.5rem; }
.sample strong { display: block; font-weight: 560; letter-spacing: -.04em; color: #fff; font-size: clamp(2.1rem, 3.8vw, 4rem); line-height: 1.45; }
.sample small { font-size: .48em; letter-spacing: -.01em; }
.sample-time::before { content: ' · '; }
.route > svg { min-width: 0; min-height: 0; width: 100%; height: 100%; fill: none; overflow: visible; }
.route path:not(.packet) { vector-effect: non-scaling-stroke; stroke-width: 1.4; }
.inbound { opacity: 1; transition: opacity .4s; }
.inbound path:not(.packet) { stroke-width: .9; opacity: .6; }
.replay .inbound { opacity: .16; }
.processor {
  display: grid; place-items: center; width: clamp(4.8rem, 8vw, 7rem); aspect-ratio: 1; border-radius: 29%;
  background: linear-gradient(145deg, #fff, #caece8); position: relative;
  box-shadow: 0 0 0 1px #fff8, 0 0 0 8px #90eff71a, 0 0 72px #64e4ff40;
}
.processor img { width: 81%; height: auto; }
.outbound path { stroke: #405365; transition: stroke .3s; }
.outbound .lit { stroke: #75e3c7; filter: drop-shadow(0 0 5px #50ffe0aa); }
.route .packet { stroke: white; stroke-width: 2; stroke-dasharray: 6 120; stroke-dashoffset: -102; stroke-linecap: round; filter: drop-shadow(0 0 4px #acffff); }
.receivers { display: flex; flex-direction: column; height: 100%; justify-content: space-between; }
.receivers div { display: flex; align-items: center; height: 20%; gap: .7em; padding-inline: 1.25em; border-radius: 12px; border: 1px solid #354859; color: #b7c2cf; background: #101c29; transition: color .3s, background .3s, border-color .3s; }
.receivers .active { color: #061922; background: #8eefd7; border-color: transparent; }
.receivers .source { color: #8eefd7; border-color: currentColor; }
.explain { max-width: 36rem; margin-inline: auto; }
.explain strong { font-size: clamp(1.2rem, 1.55vw, 1.6rem); font-weight: 550; }
.explain p { text-wrap: balance; margin-top: .6rem; min-height: 3.8em; font-size: 1.05rem; line-height: 1.9; color: #bdccdb; }
.delivery .text-link { color: #8eefd7; margin-top: 1rem; min-height: 2rem; }
@media (prefers-reduced-motion: no-preference) {
  .route .packet { animation: send .75s ease-in-out both; }
  .route .back { animation-direction: reverse; }
  .route .send { animation-delay: .66s; }
  @keyframes send { from { stroke-dashoffset: 8; } to { stroke-dashoffset: -101; } }
}
@media (max-width: 710px) {
  .drill { width: 92%; }
  .site-title { font-size: clamp(1.45rem, 6.2vw, 2rem); }
  .scenario-options { --pad: 4px; margin-top: 1.6rem; }
  .scenario-options button { font-size: clamp(.75rem, 3.35vw, .9rem); min-height: 40px; }
  .route { height: 11rem; margin-block: 2.5rem; grid-template-columns: 29% 1fr auto 1.4fr auto; }
  .sample { padding-right: .25rem; font-size: .75rem; }
  .sample span { display: block; }
  .sample-time::before { content: none; }
  .sample .point-name { font-size: .92em; }
  .route .packet { stroke-width: 4; }
  .sample strong { font-size: clamp(1.12rem, 4.9vw, 1.9rem); margin-block: .35rem; white-space: nowrap; }
  .sample small { font-size: .61em; }
  .processor { width: clamp(3rem,12vw,4rem); }
  .receivers div { justify-content: center; font-size: .8rem; padding-inline: .65em; border-radius: 8px; }
  .receivers svg { display: none; }
  .explain { width: 92%; }
  .explain p { font-size: .94rem; min-height: 5.7em; }
}
</style>
