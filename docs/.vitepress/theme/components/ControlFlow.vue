<script setup lang="ts">
import { computed } from 'vue'
import { withBase } from 'vitepress'
import ChapterCue from './ChapterCue.vue'
import Icon from './SiteIcon.vue'
import { useChoice, useMark } from './homeMotion'

const logo = useMark()

const examples = [
  { name: '采集上行', point: '实际转速', value: '1,480 rpm', result: '已采集', detail: '驱动读取电机的实际转速，按规则发给生产系统。只读点位同样可以参与采集。' },
  { name: '允许写入', point: '目标转速', value: '1,500 rpm', result: '驱动返回成功', detail: '目标转速允许写入，整数值通过类型检查。写入回执只说明这次操作的结果，实际转速还要看设备反馈。' },
  { name: '写保护拒绝', point: '实际转速', value: '只读', result: '已拦截，未下发', detail: '实际转速是只读点位。即使指令格式正确，CoreC 也会在调用设备驱动前拒绝这次写入。' },
]
const { current: choice, choose } = useChoice(0)
const current = computed(() => examples[choice.value])
const writing = computed(() => choice.value !== 0)
const blocked = computed(() => choice.value === 2)
const waves = Array.from({ length: 23 }, (_, i) => {
  const shift = (i - 11) * 9
  return `M0 72 C155 ${72 + shift} 235 ${72 - shift} 400 72 S645 ${72 + shift} 800 72`
})
</script>

<template>
  <section id="control" class="chapter" tabindex="-1" aria-labelledby="control-title">
    <div class="sheet site-width bidirectional">
    <header>
      <p class="site-kicker">双向控制</p>
      <h2 class="site-title" id="control-title">看得见现场。<br>也能控制现场。</h2>
      <p class="site-body">通过 REST API 或带签名的 MQTT 指令写入设备。CoreC 检查点位写保护和数据类型，也能限制写入频率、保留写入记录。</p>
      <a class="section-link text-link" :href="withBase('/api/data.html')">查看读写与回执 <Icon name="arrow"/></a>
    </header>
    <div class="console-demo">
      <div class="options" role="group" aria-label="模拟采集与控制" :style="{ '--choice': choice }">
        <button v-for="(item,i) in examples" :key="item.name" type="button" v-bind="choose(i)">{{ item.name }}</button>
      </div>
      <div class="duplex" :class="{ writing, blocked }" aria-hidden="true">
        <div class="lane up"><span>采集数据 →</span></div>
        <div class="lane down"><span>← 控制指令</span></div>
        <svg viewBox="0 0 800 300" preserveAspectRatio="none" fill="none">
          <g v-for="n in [0, 1]" :key="n" :transform="n ? 'translate(800 300) rotate(180)' : undefined" :class="n ? 'down' : 'up'">
            <g class="wave">
              <path v-for="wave in waves" :key="wave" :d="wave" stroke="currentColor" opacity=".53"/>
            </g>
            <path d="M0 72H800" class="track" stroke-width="1.4"/>
            <path v-if="Boolean(n) === writing" :key="choice" class="track spark" :d="blocked ? 'M0 72H400' : 'M0 72H800'" pathLength="100"/>
          </g>
          <path v-if="blocked" d="M0 228H400" class="track" stroke-dasharray="3 10" stroke-width="2" stroke="var(--muted)"/>
        </svg>
        <div class="machine"><Icon name="device"/>电机</div>
        <div class="gate"><img :src="logo" width="80" height="80" alt=""/></div>
        <div class="machine"><Icon name="display"/>业务系统</div>
        <div v-if="blocked" class="locked cc-change"><Icon name="lock"/></div>
      </div>
      <div class="receipt" role="status" aria-atomic="true">
        <div>
          <span>本地模拟</span>
          <strong :key="current.value" class="cc-change">{{ current.point }} · {{ current.value }}</strong>
          <b :key="current.result" class="cc-change" :class="{ denied: blocked }"><Icon :name="blocked ? 'lock' : 'check'"/>{{ current.result }}</b>
        </div>
        <p :key="choice" class="cc-change">{{ current.detail }}</p>
      </div>
    </div>
    </div>
    <ChapterCue to="resilience" label="查看可靠运行"/>
  </section>
</template>

<style scoped>
.bidirectional { display: grid; grid-template-columns: 52% 38%; justify-content: space-between; align-items: center; padding-top: 2.5rem; }
header { grid-area: 1 / 2; }
header .text-link { margin-top: 1.1rem; }
.console-demo { grid-area: 1 / 1; }
.options { display: grid; grid-template-columns: repeat(3, 1fr); max-width: 27rem; margin: auto; padding: .25rem; border-radius: 2rem; border: 1px solid var(--line); background: var(--panel); }
.options::before { content: ''; grid-area: 1 / 1; background: var(--tint); border-radius: inherit; transform: translateX(calc(100% * var(--choice))); transition: transform var(--settle) var(--ease); }
button { grid-row: 1; position: relative; font-size: clamp(.83rem, 1.12vw, .99rem); font-weight: 530; min-height: 2.7rem; border-radius: 2rem; }
button:first-of-type { grid-column: 1; }
button:hover, button[aria-pressed=true] { color: var(--accent); }
.duplex { --gap: clamp(2.25rem, 3.7vw, 4rem); display: flex; align-items: center; justify-content: space-between; position: relative; height: clamp(13rem, min(19vw, 37svh), 19.5rem); margin-block: 1.9rem; }
.up { color: var(--bright); }
.down { color: var(--violet); }
.duplex > svg { position: absolute; left: var(--gap); width: calc(100% - 2 * var(--gap)); height: 100%; }
g { transition: opacity var(--settle) var(--ease); }
.writing g.up, .duplex:not(.writing) g.down { opacity: .14; }
.blocked g.down { clip-path: inset(0 50% 0 0); }
.lane { position: absolute; left: 50%; translate: -50% 0; font-weight: 550; font-size: clamp(.86rem, 1.1vw, 1rem); transition: color var(--quick) var(--ease); }
.lane.up { top: 0; color: var(--accent); }
.lane.down { bottom: 0; }
.writing .lane.up, .duplex:not(.writing) .lane.down { color: var(--muted); }
.machine { display: grid; justify-items: center; gap: .5rem; font-size: clamp(.83rem, 1.12vw, 1rem); width: calc(2 * var(--gap)); position: relative; font-weight: 540; }
.machine::before { content: ''; position: absolute; inset: -75% 50% -75% auto; border-left: 1px solid var(--line); z-index: -1; }
.machine svg { width: 2.4em; height: 2.4em; stroke-width: 1.45; }
.gate, .locked { display: grid; place-items: center; border-radius: 50%; background: var(--paper); }
.gate { width: clamp(3.65rem, 6.5vw, 7.2rem); aspect-ratio: 1; position: relative; box-shadow: 0 0 0 1px var(--line), 0 0 4rem #11b7b628; }
.gate img { width: 84%; height: auto; }
.locked { position: absolute; top: 76%; left: 50%; transform: translate(-50%, -50%); width: 2.5rem; aspect-ratio: 1; color: var(--amber); border: 1px solid; }
.receipt { border-top: 1px solid var(--line); padding-top: 1.3rem; }
.receipt div, .receipt b { display: flex; align-items: center; flex-wrap: wrap; gap: .55rem 1rem; }
.receipt div { font-size: clamp(.91rem, 1.13vw, 1.08rem); }
.receipt strong, .receipt b { font-weight: 560; }
.receipt span { color: var(--muted); font-size: .88em; }
.receipt b { margin-left: auto; color: var(--accent); gap: .3rem; }
.receipt .denied { color: var(--amber); }
.receipt p { margin-top: .8rem; min-height: 3.8em; font-size: .96rem; color: var(--body); line-height: 1.9; }
@media (prefers-reduced-motion: no-preference) {
  .playing .receipt b:not(.denied) svg { stroke-dasharray: 26; animation: confirm var(--settle) var(--ease); }
  @keyframes confirm { from { stroke-dashoffset: 26; } to { stroke-dashoffset: 0; } }
  .duplex .spark { stroke-width: 5; animation-duration: 2.9s; }
  .duplex:not(.writing) .up .wave, .writing .down .wave {
    transform-box: fill-box; transform-origin: center;
    animation: breathe 4.8s ease-in-out infinite var(--clock, paused);
  }
  @keyframes breathe { 50% { scale: 1 .54; } }
  @supports (animation-timeline: view()) and (animation-range: entry) {
    .duplex { view-timeline: --two-way; }
    .duplex > svg { animation: pair var(--ease) both; animation-timeline: --two-way; animation-range: entry 5% entry 90%; }
    @keyframes pair { from { opacity: 0; } }
  }
}
@media (max-width: 850px) {
  .bidirectional { grid-template-columns: 100%; gap: .65rem; padding-top: 1.3rem; }
  header .text-link { margin-top: .4rem; }
  header .site-body { font-size: .94rem; }
  header, .console-demo { grid-area: auto; }
  .console-demo { width: min(100%, 36rem); margin-inline: auto; }
  .duplex { margin-block: .9rem; height: clamp(10.8rem, 22svh, 16rem); }
  .receipt { padding-top: .85rem; }
  .receipt p { min-height: 5.25em; margin-top: .5rem; font-size: .94rem; line-height: 1.75; }
}
@media (max-width: 480px) {
  .receipt span { flex-basis: 100%; }
  .receipt div { column-gap: .4rem; font-size: .875rem; }
  button { font-size: clamp(.78rem, 3.6vw, .92rem); }
}
</style>
