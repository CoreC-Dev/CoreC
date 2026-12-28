<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useData, withBase } from 'vitepress'
import Icon from './SiteIcon.vue'
import { paintSignal, pathFor, samples, strand } from './signal'

const { isDark } = useData()
const channels = [
  { label: '温度', name: 'temperature', unit: '°C', min: 20, max: 30, values: [21.6,22.4,22.1,23.4,23.5,25.8,25.5,24.2,24.5,23.4,23.8,24.3,26.4,26.1,27.8,27.2,26.3,26.6,24.8,25.1,23.2,23.7,24.1,26.4,25.8,27,28.2,26.7,26.9,25.6,24.8] },
  { label: '压力', name: 'pressure', unit: 'kPa', min: 130, max: 150, values: [145,143,144,140,139,137,138,135,136,138,137,140,143,142,144,145,142,141,140,137,138,134,136,139,141,139,141,144,145,141,142] },
  { label: '转速', name: 'speed', unit: 'rpm', min: 800, max: 1600, values: [940,950,1000,1080,1080,1200,1220,1200,1200,1300,1280,1100,980,980,980,1000,1180,1180,1250,1250,1400,1480,1480,1480,1500,1520,1500,1480,1500,1500,1500] },
].map(item => ({ ...item, points: samples(item.values, item.min, item.max) }))
const selected = ref(0)
const channel = computed(() => channels[selected.value])
const lastIndex = channels[0].points.length - 1
const cursor = ref(lastIndex)
const clock = (i: number) => `09:41:${String(i).padStart(2, '0')}`
const sample = computed(() => ({
  tag: channel.value.name, time: clock(cursor.value),
  value: channel.value.values[cursor.value], unit: channel.value.unit,
}))
const paused = ref(false)
const stage = ref<HTMLElement>()
const pin = ref<HTMLElement>()
const showcase = ref<HTMLElement>()
const plot = ref<HTMLElement>()
const canvas = ref<HTMLCanvasElement>()
const enhanced = ref(false)
const staticLines = Array.from({ length: 22 }, (_, j) => pathFor(
  Array.from({ length: 101 }, (_, i) => strand(i / 100, j / 21, 0, false))
))

function probe(event: PointerEvent) {
  if (event.pointerType !== 'mouse') return
  const bounds = plot.value!.getBoundingClientRect()
  const fraction = (event.clientX - bounds.x) / bounds.width
  cursor.value = Math.round(Math.min(1, Math.max(0, fraction)) * lastIndex)
}

// Scroll position drives the same transition in either direction.
const ramp = (a: number, b: number, t: number) => {
  const p = Math.max(0, Math.min(1, (t - a) / (b - a)))
  return p * p * (3 - 2 * p)
}
let progress = 0
let dispose: (() => void) | undefined
function followFocus(destination: 'overview' | 'dashboard', event: FocusEvent) {
  if (!enhanced.value || event.target === event.currentTarget) return
  if ((destination === 'overview' && progress > .25) || (destination === 'dashboard' && progress < .85)) {
    document.getElementById(destination)?.scrollIntoView({ behavior: 'instant' })
  }
}
onMounted(() => {
  const root = stage.value!, screen = pin.value!, graph = plot.value!, surface = canvas.value!
  const ctx = surface.getContext('2d')
  if (!ctx || !window.ResizeObserver || !window.IntersectionObserver) return
  const media = matchMedia('(prefers-reduced-motion: no-preference) and (min-height: 660px)')
  let width = 0, height = 0, distance = 0, time = 0, lastTime = 0, raf = 0
  let target = 0, pointer = 0, visible = true, dirty = true, measure = true
  let rect: DOMRect, settled = false
  function size() {
    width = screen.clientWidth
    height = screen.clientHeight
    distance = Math.max(1, root.offsetHeight - height)
    const ratio = Math.min(2, devicePixelRatio || 1, Math.sqrt(4_000_000 / (width * height)))
    surface.width = Math.round(width * ratio)
    surface.height = Math.round(height * ratio)
    ctx!.setTransform(ratio, 0, 0, ratio, 0, 0)
    // The console's final transform is the identity, independent of scroll progress.
    let x = 0, y = 0
    for (let el: HTMLElement | null = graph; el && el !== screen; el = el.offsetParent as HTMLElement | null) {
      x += el.offsetLeft + el.clientLeft
      y += el.offsetTop + el.clientTop
    }
    rect = new DOMRect(x, y, graph.clientWidth, graph.clientHeight)
    measure = false
  }
  function draw(now: number) {
    raf = 0
    if (!enhanced.value || document.hidden) return
    if (measure) size()
    if (dirty) {
      progress = Math.max(0, Math.min(1, -root.getBoundingClientRect().top / distance))
      const set = (key: string, value: number) => screen.style.setProperty(`--${key}`, value.toFixed(4))
      set('leave', ramp(0, .36, progress))
      set('pull', ramp(.13, .7, progress))
      set('frame', ramp(.18, .59, progress))
      set('trace', ramp(.72, .83, progress))
      set('caption', ramp(.62, .93, progress))
      screen.classList.toggle('leaving', progress > .27)
      screen.classList.toggle('in-console', progress >= .72)
      dirty = false
    }
    const zoom = ramp(.05, .72, progress)
    if (progress >= .83) {
      if (!settled) ctx!.clearRect(0, 0, width, height)
      settled = true
      return
    }
    settled = false
    const play = !paused.value && visible && zoom < 1
    if (play) {
      time += Math.min(64, now - lastTime) * .00031
      pointer += (target - pointer) * .065
    }
    lastTime = now
    paintSignal(ctx!, width, height, rect, channel.value.points, zoom, time, isDark.value, pointer)
    if (play) raf = requestAnimationFrame(draw)
  }
  function refresh() {
    dirty = true
    if (enhanced.value && !raf) raf = requestAnimationFrame(draw)
  }
  function resize() {
    measure = true
    refresh()
  }
  function preference() {
    enhanced.value = media.matches
    resize()
  }
  function steer(event: PointerEvent) {
    if (width && progress < .72) target = (event.clientX / width - .5) * 1.6
  }
  const observer = new ResizeObserver(resize)
  observer.observe(screen)
  observer.observe(graph)
  const visibility = new IntersectionObserver(([entry]) => {
    visible = entry.isIntersecting
    refresh()
  })
  visibility.observe(root)
  preference()
  media.addEventListener('change', preference)
  window.addEventListener('scroll', refresh, { passive: true })
  document.addEventListener('visibilitychange', refresh)
  screen.addEventListener('pointermove', steer)
  watch([paused, isDark, selected], refresh)
  dispose = () => {
    observer.disconnect()
    visibility.disconnect()
    media.removeEventListener('change', preference)
    window.removeEventListener('scroll', refresh)
    document.removeEventListener('visibilitychange', refresh)
    screen.removeEventListener('pointermove', steer)
    cancelAnimationFrame(raf)
  }
})
onUnmounted(() => dispose?.())
</script>

<template>
  <section ref="stage" class="sequence" id="overview" :class="{ enhanced, paused }" aria-labelledby="main-title" tabindex="-1">
    <div ref="pin" class="pin">
      <div class="intro" @focusin="followFocus('overview', $event)">
        <svg class="poster" aria-hidden="true" viewBox="0 0 1000 400" preserveAspectRatio="none">
          <defs><linearGradient id="spectrum"><stop stop-color="#7445ec"/><stop offset=".33" stop-color="#008eea"/><stop offset=".7" stop-color="#00bfbb"/><stop offset="1" stop-color="#85d474"/></linearGradient></defs>
          <path v-for="d in staticLines" :key="d" :d="d" fill="none" stroke="url(#spectrum)" stroke-width="1.3" opacity=".52"/>
        </svg>
        <div class="hero-copy">
          <h1 id="main-title">CoreC</h1>
          <p>开源工业数据采集与控制引擎</p>
          <span class="promise"><span>连接工业设备，在边缘处理数据，</span><span>从业务系统下发控制指令。</span></span>
          <div class="site-actions">
            <a class="site-button primary" :href="withBase('/guide/quickstart.html')">快速开始 <Icon name="arrow"/></a>
            <a class="site-button secondary" href="https://github.com/CoreC-Dev/CoreC" target="_blank" rel="noopener">查看 GitHub <Icon name="external"/></a>
          </div>
        </div>
        <div class="hero-controls site-width">
          <button class="motion-control" type="button" :aria-label="paused ? '播放信号动画' : '暂停信号动画'" @click="paused = !paused"><Icon :name="paused ? 'play' : 'pause'"/></button>
          <a href="#dashboard" target="_self" class="scroll-cue">查看控制台 <Icon name="down"/></a>
        </div>
      </div>
      <canvas ref="canvas" aria-hidden="true"/>
      <div ref="showcase" class="showcase" role="region" tabindex="-1" aria-labelledby="dashboard-title" @focusin="followFocus('dashboard', $event)">
        <div class="console">
          <div class="bar">
            <img :src="withBase('/favicon.svg')" alt="" width="32" height="32"/> CoreC Dashboard
            <span>模拟数据</span>
          </div>
          <div class="workspace">
            <div class="measurements" role="group" aria-label="选择模拟测点" :style="{ '--selected': selected }">
              <button v-for="(item,i) in channels" :key="item.name" type="button" :aria-pressed="selected === i" @click="selected = i">
                <span>{{ item.label }}</span>
                <strong>{{ item.values[cursor] }} <small>{{ item.unit }}</small></strong>
                <svg viewBox="0 0 1000 400" preserveAspectRatio="none" aria-hidden="true"><path :d="pathFor(item.points)" fill="none" stroke="currentColor" stroke-width="1.6" vector-effect="non-scaling-stroke"/></svg>
              </button>
            </div>
            <div class="trend">
              <div class="trend-heading"><strong>PLC-01</strong> / {{ sample.tag }} <span>{{ sample.time }} · {{ sample.value }} {{ sample.unit }}</span></div>
              <div class="chart">
                <div class="axis"><span v-for="i in 5" :key="i">{{ channel.max - (channel.max - channel.min) * (i - 1) / 4 }}</span></div>
                <div ref="plot" class="plot" @pointermove="probe" @pointerdown="probe">
                  <svg viewBox="0 0 1000 400" preserveAspectRatio="none" aria-hidden="true">
                    <defs><linearGradient id="under-trace" x2="0" y2="1"><stop stop-color="currentColor" stop-opacity=".22"/><stop offset="1" stop-color="currentColor" stop-opacity="0"/></linearGradient></defs>
                    <g :key="channel.name" class="trace">
                      <path :d="`${pathFor(channel.points)} V400 H0 Z`" fill="url(#under-trace)"/>
                      <path :d="pathFor(channel.points)" stroke="currentColor" stroke-linecap="round" stroke-linejoin="round" stroke-width="2.5" fill="none" vector-effect="non-scaling-stroke"/>
                    </g>
                  </svg>
                  <i class="needle" :style="{ left: `${cursor / lastIndex * 100}%`, '--y': `${channel.points[cursor] * 100}%` }"/>
                  <input type="range" min="0" :max="lastIndex" step="1" v-model.number="cursor" :aria-label="`查看模拟${channel.label}读数`" :aria-valuetext="`${sample.time}，${sample.value} ${sample.unit}`"/>
                  <div class="ticks"><span v-for="i in [0,10,20,30]" :key="i">{{ clock(i) }}</span></div>
                </div>
              </div>
            </div>
          </div>
        </div>
        <div class="caption">
          <h2 id="dashboard-title">CoreC Dashboard</h2>
          <p>在浏览器里切换站点、回看趋势、查告警，也能核对写入回执。</p>
          <a href="https://dash.liusy.eu.org/" target="_blank" rel="noopener" class="text-link">打开控制台 <Icon name="external"/></a>
          <small>在线版需连接你自己的 HTTPS 实例，并允许跨域访问。</small>
        </div>
      </div>
    </div>
    <div id="dashboard" tabindex="-1" @focus="showcase?.focus({ preventScroll: true })"/>
  </section>
  <slot :trace="pathFor(channel.points)"/>
</template>

<style scoped src="./signal.css"></style>
