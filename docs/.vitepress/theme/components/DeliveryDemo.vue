<script setup lang="ts">
import { computed, ref } from 'vue'
import { withBase } from 'vitepress'
import Icon from './SiteIcon.vue'

const situations = [
  { key: 'device', label: '设备离线', action: '退避重连', note: '一台 PLC 失去连接，驱动在后台自动重连，逐渐拉长尝试间隔。连续失败达到设定次数后，断路器转入低频重试。' },
  { key: 'slow', label: '读取超时', action: '降低采集频率', note: '采集任务有读取时限。连续读取失败时，调度器会降低这组任务的采集频率，恢复正常后再按原周期读取。' },
  { key: 'quality', label: '数据质量异常', action: '按策略处理', note: '设备返回的值不可信？可以丢弃、标记后发布，或触发告警。这里选择标记：清空数值，保留异常质量标识。' },
  { key: 'fallback', label: '主站不可用', action: '重试与备用通道', note: '配置重试和备用通道后，主站重试仍未确认的数据会交给备站尝试一次。下一批数据仍从主站开始。' },
  { key: 'buffer', label: '网络中断', action: '本地缓冲', note: '主备站都无法确认时，启用磁盘缓冲的 CoreC 会把未确认的批次留在本地。空间有限，缓冲满时会淘汰旧批次。' },
  { key: 'replay', label: '网络恢复', action: '自动补发', note: '网络恢复后，CoreC 通过原通道补发缓冲数据，保留采集时间。此前若只是回执丢失，接收端仍需去重。' },
]
const state = ref('buffer')
const scene = computed(() => situations.find(item => item.key === state.value)!)
const inputs = computed(() => [
  { label: 'PLC', status: state.value === 'device' ? '重连中' : '' },
  { label: '仪表', status: state.value === 'slow' ? '降频' : '' },
  { label: '传感器', status: state.value === 'quality' ? '已标记' : '' },
])
const outputs = computed(() => [
  { label: '主站', status: ['buffer', 'fallback'].includes(state.value) ? '离线' : state.value === 'replay' ? '补发中' : '发送' },
  { label: '备站', status: state.value === 'buffer' ? '离线' : state.value === 'fallback' ? '尝试发送' : '待命' },
])
const paths = [
  'M0 50C260 50 224 175 500 175', 'M0 175H500', 'M0 300C260 300 224 175 500 175',
  'M500 175C739 175 727 87.5 1000 87.5', 'M500 175C739 175 727 262.5 1000 262.5',
  'M500 175V309',
]
const status = computed(() => [
  ...inputs.value.map(item => item.status ? 'affected' : 'live'),
  ...outputs.value.map(item => item.status === '离线' ? 'offline' : item.status === '待命' ? 'standby' : 'live'),
  ['buffer', 'replay'].includes(state.value) ? 'live' : 'standby',
])
</script>

<template>
  <section id="resilience" class="delivery" tabindex="-1" aria-labelledby="resilience-title">
    <div class="site-width">
      <header>
        <p class="site-kicker">可靠运行</p>
        <h2 class="site-title" id="resilience-title">设备会掉线，网络也会中断。</h2>
      </header>
      <div class="simulation">
        <div class="conditions" role="group" aria-label="模拟现场状况">
          <button v-for="item in situations" :key="item.key" type="button" :aria-pressed="state === item.key" @click="state = item.key">
            {{ item.label }}<span>{{ item.action }}</span><Icon name="arrow"/>
          </button>
        </div>
        <div class="model">
          <div class="network" :class="state" aria-hidden="true">
            <div class="devices">
              <div v-for="item in inputs" :key="item.label" :class="{ affected: item.status }"><Icon name="device"/>{{ item.label }}<small>{{ item.status }}</small></div>
            </div>
            <div class="bus">
              <svg viewBox="0 0 1000 350" preserveAspectRatio="none" fill="none">
                <g v-for="(path, i) in paths" :key="path" :class="status[i]">
                  <path :d="path" class="track cable"/>
                  <path v-if="status[i] === 'live'" :key="state" :d="path" :class="['track','spark',{ back: i === 5 && state === 'replay' }]" pathLength="100"/>
                </g>
              </svg>
              <div class="processor">
                <svg viewBox="-140 -140 280 280" fill="none">
                  <g :key="state"><circle v-for="j in 10" :key="j" :r="48 + j * 9" :opacity=".45 - .04 * j" :stroke-dasharray="j % 2 ? '1 4' : 'none'" stroke="currentColor"/></g>
                </svg>
                <img width="100" height="100" :src="withBase('/favicon.svg')" alt=""/>
              </div>
              <div class="disk"><span :key="state"><i v-for="n in 12" :key="n" :style="{ '--n': n }"/></span>磁盘缓冲</div>
            </div>
            <div class="servers">
              <div v-for="(item,i) in outputs" :key="item.label" :class="status[i+3]"><Icon name="cloud"/>{{ item.label }}<small>{{ item.status }}</small></div>
            </div>
          </div>
          <div class="cause" role="status" aria-atomic="true">
            <strong>模拟 · {{ scene.label }}</strong>
            <p>{{ scene.note }}</p>
          </div>
        </div>
      </div>
      <a class="section-link text-link" :href="withBase('/architecture/dataflow.html')">了解数据分发与补发机制 <Icon name="arrow"/></a>
    </div>
  </section>
</template>

<style scoped>
.delivery { --accent: #78edd2; color: #f4f8fc; background: radial-gradient(ellipse 47% 57% at 67% 45%, #103347, transparent), #070f1a; padding-block: clamp(5rem,8vw,8.5rem); text-align: center; isolation: isolate; }
.simulation { display: grid; grid-template-columns: 31% 60%; align-items: center; justify-content: space-between; margin: clamp(2.2rem, 5.2vw, 5.5rem) 0 2.8rem; }
.conditions { display: grid; border-top: 1px solid #fff2; }
button { display: grid; grid-template-columns: 1fr auto 1.25rem; align-items: center; gap: .8rem; text-align: left; min-height: clamp(3.8rem, 5.3vw, 5.3rem); font-weight: 520; font-size: clamp(1rem, 1.32vw, 1.28rem); border-bottom: 1px solid #fff2; transition: color .3s, border-color .3s; }
button span { color: #afc2d7; font-size: .85em; font-weight: 440; }
button svg { opacity: 0; translate: -.5rem; transition: opacity .4s, translate .45s var(--ease); }
button[aria-pressed=true], button:hover { color: var(--accent); border-color: currentColor; }
button[aria-pressed=true] svg { opacity: 1; translate: 0; }
button[aria-pressed=true] span { color: currentColor; }
.network { position: relative; display: grid; grid-template-columns: 5.2rem 1fr 5.2rem; height: clamp(19rem, 24vw, 24rem); }
.network::before { content: ''; position: absolute; inset: -25% -10%; background: radial-gradient(circle, #91d8ff5c .75px, transparent 1px) 50% / 16px 16px; mask-image: radial-gradient(ellipse closest-side, black 10%, transparent); z-index: -1; }
.devices, .servers { display: grid; grid-auto-rows: 1fr; align-items: center; }
.devices { margin-block: -4%; }
.devices > div, .servers > div { display: grid; justify-items: center; gap: .3rem; font-size: .96rem; transition: color .45s; position: relative; }
.devices svg, .servers svg { width: 2rem; height: 2rem; stroke-width: 1.35; }
small { position: absolute; top: 100%; font-size: .82em; }
.bus { position: relative; display: grid; place-items: center; }
.bus > svg { position: absolute; width: 100%; height: 100%; overflow: visible; }
g { transition: color .44s; }
.live { color: var(--accent); }
.standby { color: #9fb3c7; }
.offline, .affected { color: #ffc381; }
.cable { stroke-width: 1.5; filter: drop-shadow(0 0 5px #55e7d7b0); }
.offline .cable, .standby .cable, .affected .cable { stroke-dasharray: 3 7; opacity: .65; filter: none; }
.standby .cable { opacity: .3; }
.spark { stroke: white; filter: drop-shadow(0 0 5px #7bfde1); }
g:nth-child(n+4) .spark { animation-delay: .7s; }
.replay g:nth-child(6) .back { animation-direction: reverse; animation-delay: 0s; }
.processor { position: absolute; width: clamp(4.7rem, 8vw, 8.5rem); aspect-ratio: 1; display: grid; place-items: center; background: #0a222f; border-radius: 50%; box-shadow: 0 0 0 1px #74f6ef4d, 0 0 4rem #37e7da47; }
.processor svg { position: absolute; width: 265%; color: var(--accent); }
.processor img { width: 86%; height: auto; }
.disk { position: absolute; top: 88%; color: #b6cad9; font-size: .84rem; }
.disk span { display: flex; gap: 3px; padding: 6px; margin-bottom: .35rem; border-radius: 6px; background: #0e2331; border: 1px solid #6ebbb97d; }
.disk i { width: clamp(4px,.44vw,7px); height: 1rem; border-radius: 2px; background: #314859; }
.buffer .disk i { background: #8cf7df; box-shadow: 0 0 12px #78e9ff55; }
.cause { width: min(100%, 37rem); margin: 3.6rem auto 0; text-align: center; line-height: 1.85; }
.cause strong { font-size: 1.05rem; font-weight: 570; }
.cause p { color: #bfd0df; font-size: clamp(.94rem, 1.14vw, 1.08rem); margin: .58rem auto 0; text-wrap: balance; min-height: 5.55em; }
@media (prefers-reduced-motion: no-preference) {
  .processor g { transform-origin: center; animation: radiate 1.6s var(--ease); }
  @keyframes radiate { from { scale: .42; opacity: 0; } }
  .buffer .disk i { animation: fill .32s calc(.85s + var(--n) * 65ms) both; }
  .replay .disk i { animation: fill .35s calc(var(--n) * 65ms) reverse both; }
  @keyframes fill { from { background: #314859; } to { background: #8cf7df; } }
}
@media (max-width: 1040px) {
  .simulation { grid-template-columns: 35% 59%; }
  button { gap: .6rem; }
  .network { grid-template-columns: 4rem 1fr 4rem; }
}
@media (max-width: 820px) {
  .simulation { grid-template-columns: 100%; margin-bottom: 1.4rem; gap: 2.35rem; }
  .delivery { padding-block: 4rem; }
  .site-title { font-size: clamp(1.55rem,6.8vw,2.4rem); }
  .conditions { grid-template-columns: repeat(3,1fr); gap: 0 .65rem; border: 0; }
  button { display: flex; flex-direction: column; justify-content: center; align-items: center; min-height: 4.9rem; gap: .2rem; font-size: clamp(.79rem, 3.6vw, 1rem); }
  button svg { display: none; }
  button[aria-pressed=true] { border-bottom-width: 3px; }
  .model { max-width: 35rem; width: 100%; margin-inline: auto; }
  .network { height: 16rem; grid-template-columns: 3.5rem 1fr 3.5rem; }
  .devices > div, .servers > div { font-size: .84rem; gap: .16rem; }
  .devices svg, .servers svg { width: 1.6rem; height: 1.6rem; }
  .processor { width: 4.35rem; }
  .cause { margin-top: 3rem; }
  .cause p { min-height: 7.4em; }
}
</style>
