<script setup lang="ts">
import { computed, ref } from 'vue'
import { withBase } from 'vitepress'
import { pathFor } from './signal'
import Icon from './SiteIcon.vue'

const props = defineProps<{
  channel: { name: string; label: string; unit: string; min: number; max: number; values: number[]; points: number[] }
  cursor: number
  time: string
}>()
const settings = ref<Record<string, { threshold: number; step: number }>>({
  temperature: { threshold: 25, step: .1 },
  pressure: { threshold: 140, step: 1 },
  speed: { threshold: 1400, step: 10 },
})
const rule = computed(() => settings.value[props.channel.name])
const value = computed(() => props.channel.values[props.cursor])
const matches = computed(() => value.value > rule.value.threshold)
const count = computed(() => props.channel.values.filter(point => point > rule.value.threshold).length)
const level = computed(() => (props.channel.max - rule.value.threshold) / (props.channel.max - props.channel.min))
const trace = computed(() => pathFor(props.channel.points))
// The ring and the sampled line share a vertex for each second.
const loop = computed(() => props.channel.points.map((_, i, points) => {
  const angle = i / (points.length - 1) * Math.PI * 2
  return `${i ? 'L' : 'M'}${(500 - 74 * Math.sin(angle)).toFixed(1)} ${(200 + 170 * Math.cos(angle)).toFixed(1)}`
}).join(''))
</script>

<template>
  <section id="rules" class="site-width" aria-labelledby="rules-title" tabindex="-1">
    <div class="rule-copy">
      <h2 class="site-title" id="rules-title">触发告警，<br>也不耽误转发。</h2>
      <p class="site-body">调一调网关的{{ channel.label }}阈值，看看哪些读数会告警。告警规则设为 <code>continue: true</code>，命中后还能继续匹配下一条转发规则。</p>
      <code class="expression">tag == '{{ channel.name }}' &amp;&amp; value &gt; {{ rule.threshold }}</code>
      <a :href="withBase('/guide/rules.html')" class="text-link">了解规则引擎 <Icon name="arrow"/></a>
    </div>
    <div class="tuner" :class="{ matches }">
      <div class="verdict" role="status" aria-atomic="true">
        <span>模拟{{ channel.label }} · {{ time }}</span><strong>{{ value }} {{ channel.unit }}</strong>
        <span class="outcome">{{ matches ? '触发告警' : '未触发告警' }} · 继续转发</span>
      </div>
      <div class="rule-plot" aria-hidden="true" :style="{ '--level': `${level * 100}%` }">
        <svg viewBox="0 0 1000 400" preserveAspectRatio="none" fill="none">
          <defs>
            <linearGradient id="range-fill" x2="0" y2="1"><stop stop-color="currentColor" stop-opacity=".24"/><stop offset="1" stop-color="currentColor" stop-opacity="0"/></linearGradient>
            <clipPath id="above-limit"><rect width="1000" :height="400 * level"/></clipPath>
          </defs>
          <path class="fill" :d="`${trace} V400 H0Z`" fill="url(#range-fill)"/>
          <path class="line main-line" :d="trace" :style="{ '--loop': `path('${loop}')` }"/>
          <g clip-path="url(#above-limit)" class="over">
            <path :d="`${trace} V400 H0Z`" fill="currentColor" opacity=".24"/>
            <path class="line" :d="trace"/>
          </g>
        </svg>
        <div class="limit"><span>{{ rule.threshold }}</span></div>
        <i :style="{ left: `${cursor / (channel.values.length - 1) * 100}%`, top: `${channel.points[cursor] * 100}%` }"/>
      </div>
      <div class="scale"><span>09:41:00</span><span>共 {{ channel.values.length }} 个读数，{{ count }} 个超限</span><span>09:41:30</span></div>
      <label for="threshold">{{ channel.label }}告警阈值 <strong>{{ rule.threshold }} {{ channel.unit }}</strong></label>
      <input id="threshold" type="range" :key="channel.name" :min="channel.min" :max="channel.max" :step="rule.step"
        v-model.number="rule.threshold" :aria-valuetext="`${rule.threshold} ${channel.unit}`" :style="{ '--fill': `${(1 - level) * 100}%` }"/>
      <div class="scale"><span>{{ channel.min }} {{ channel.unit }}</span><span>{{ channel.max }} {{ channel.unit }}</span></div>
    </div>
  </section>
</template>

<style scoped>
#rules {
  display: grid; grid-template-columns: 52% 38%; align-items: center;
  justify-content: space-between; padding-block: clamp(6rem, 11vw, 12rem); border-top: 1px solid var(--line);
}
.rule-copy { grid-area: 1 / 2; }
.rule-copy .expression { display: block; margin-top: 1rem; color: var(--accent); font-size: clamp(.8rem, 1.16vw, 1rem); overflow-wrap: anywhere; }
.rule-copy code { font-size: .92em; color: var(--ink); font-weight: 540; }
.text-link { margin-top: 1rem; color: var(--accent); }
.tuner { font-variant-numeric: tabular-nums; --status: var(--accent); --mark: var(--bright); }
.matches { --status: var(--amber); --mark: var(--peak); }
.verdict, label, .scale { display: flex; justify-content: space-between; align-items: baseline; }
.verdict { justify-content: start; gap: .4em 1em; flex-wrap: wrap; font-size: clamp(.88rem, 1.1vw, 1.125rem); color: var(--body); }
.verdict strong { font-size: 1.32em; color: var(--ink); letter-spacing: -.02em; }
.outcome { margin-left: auto; color: var(--status); font-weight: 560; }
.rule-plot {
  margin: 2rem .5rem 1rem 2.9rem; height: clamp(10rem, 16vw, 17rem); position: relative; color: var(--bright);
  background: linear-gradient(var(--line) 1px, transparent 1px) 0 0 / 100% 25%; border-bottom: 1px solid var(--line);
}
.rule-plot svg { width: 100%; height: 100%; display: block; }
.line { stroke: currentColor; stroke-width: 2.6; stroke-linejoin: round; vector-effect: non-scaling-stroke; }
.over { color: var(--peak); }
.limit { position: absolute; top: var(--level); width: 100%; color: var(--amber); border-top: 1px dashed; }
.limit span { position: absolute; right: calc(100% + .5rem); font-size: .84rem; font-weight: 590; translate: 0 -54%; }
.rule-plot i { position: absolute; translate: -50% -50%; width: .85rem; height: .85rem; border-radius: 50%; background: var(--mark); box-shadow: 0 0 0 3px var(--paper), 0 0 0 7px color-mix(in srgb, var(--mark) 21%, transparent); }
.scale { font-size: .8rem; color: var(--muted); }
.rule-plot + .scale { margin-left: 2.9rem; }
label { margin-top: 2rem; font-size: .94rem; font-weight: 540; }
label strong { font-size: 1.16rem; font-weight: 590; color: var(--amber); }
input {
  --rail: color-mix(in srgb, var(--muted) 75%, var(--paper)); --thumb: 1.35rem; --bar: .27rem;
  appearance: none; display: block; cursor: pointer; width: 100%; height: 2.75rem; margin: 0; background: transparent; border: 0;
}
input:focus-visible { outline: 3px solid var(--accent); outline-offset: 3px; border-radius: 6px; }
input::-webkit-slider-runnable-track { height: var(--bar); background: linear-gradient(90deg, var(--amber) var(--fill), var(--rail) var(--fill)); border-radius: 1rem; }
input::-moz-range-track { height: var(--bar); background: var(--rail); border-radius: 1rem; }
input::-moz-range-progress { height: var(--bar); background: var(--amber); border-radius: 1rem; }
input::-webkit-slider-thumb { appearance: none; width: var(--thumb); height: var(--thumb); margin-top: calc((var(--bar) - var(--thumb)) / 2); border: 3px solid var(--amber); border-radius: 50%; background: var(--paper); }
input::-moz-range-thumb { box-sizing: border-box; width: var(--thumb); height: var(--thumb); border: 3px solid var(--amber); border-radius: 50%; background: var(--paper); }
@media (forced-colors: active) { input { appearance: auto; } }
@media (prefers-reduced-motion: no-preference) {
  @supports (animation-timeline: view()) and (animation-range: entry) {
    .rule-plot { view-timeline: --unwind; }
    .main-line, .over, .fill, .limit, .rule-plot i { animation: mark linear both; animation-timeline: --unwind; animation-range: entry 54% entry 95%; }
    @supports (d: path('M0 0')) {
      .main-line { animation-name: unfold; animation-range: entry 5% entry 88%; animation-timing-function: var(--ease); }
    }
  }
}
@keyframes unfold { from { d: var(--loop); } }
@keyframes mark { from { opacity: 0; } }
@media (max-width: 980px) {
  #rules { grid-template-columns: 53% 41%; }
  .verdict { font-size: .83rem; gap: .35rem; }
}
@media (max-width: 740px) {
  #rules { grid-template-columns: 100%; gap: 2.2rem; padding-block: 4.5rem 5rem; }
  .rule-copy { grid-area: auto; }
  .text-link { margin-top: .4rem; }
  .rule-plot { margin-left: 2.6rem; }
  .rule-plot + .scale { margin-left: 0; }
  .scale { font-size: .72rem; }
  .outcome { flex-basis: 100%; margin-left: 0; }
  .verdict { justify-content: space-between; font-size: .94rem; }
}
</style>
