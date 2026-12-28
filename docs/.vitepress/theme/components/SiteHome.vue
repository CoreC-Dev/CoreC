<script setup lang="ts">
import { nextTick, onMounted, onUnmounted, ref } from 'vue'
import { useData, withBase } from 'vitepress'
import SignalStage from './SignalStage.vue'
import ProtocolFlow from './ProtocolFlow.vue'
import RuleTuner from './RuleTuner.vue'
import ControlFlow from './ControlFlow.vue'
import DeliveryDemo from './DeliveryDemo.vue'
import ChapterCue from './ChapterCue.vue'
import Icon from './SiteIcon.vue'
import { useHomeMotion } from './homeMotion'
import { settleWheel } from './wheel'

const home = ref<HTMLElement>()
const { paused, playing, logo } = useHomeMotion(home)

const { isDark } = useData()
const repo = 'https://github.com/CoreC-Dev/CoreC'
const sections = [
  { id: 'overview', name: '概览' },
  { id: 'dashboard', name: '控制台' },
  { id: 'engine', name: '协议' },
  { id: 'chain', name: '链式核心' },
  { id: 'rules', name: '规则引擎' },
  { id: 'control', name: '双向控制' },
  { id: 'resilience', name: '可靠性' },
  { id: 'deploy', name: '部署' },
  { id: 'resources', name: '文档' },
]
const resources = [
  { name: '使用指南', text: '接入你的第一台设备', link: 'guide/introduction' },
  { name: '配置参考', text: '驱动、点位、传输和规则', link: 'config/global' },
  { name: '数据读写', text: '写入前检查点位写保护和数据类型', link: 'api/data' },
  { name: 'API 参考', text: 'REST 和 WebSocket', link: 'api/overview' },
  { name: '架构设计', text: '从采集调度到数据分发', link: 'architecture/overview' },
  { name: 'MCP 服务', text: '让助手查询点位和告警，默认只读', link: 'guide/mcp' },
]
const docs = (route: string) => withBase(`/${route}.html`)

const ready = ref(false)
const expanded = ref(false)
const menuButton = ref<HTMLButtonElement>()
const active = ref('overview')
const header = ref<HTMLElement>()
const atTop = ref(true)
const compact = ref(false)
let menuMedia: MediaQueryList
function resizeMenu() {
  compact.value = menuMedia.matches
  expanded.value = false
}

function switchTheme() {
  const toggle = () => { isDark.value = !isDark.value }
  if (!playing.value || !document.startViewTransition) return toggle()
  const transition = document.startViewTransition(async () => {
    toggle()
    await nextTick()
  })
  // A newer click can supersede the snapshot. The theme update still runs.
  void transition.ready.catch(() => {})
}

function dismissMenu() {
  if (!expanded.value) return
  expanded.value = false
  menuButton.value?.focus()
}
function closeOutside(event: Event) {
  if (!header.value?.contains(event.target as Node)) expanded.value = false
}
let landmarks: HTMLElement[] = []
let starts: number[] = []
let sizes: ResizeObserver | undefined
let stopWheel: (() => void) | undefined
function measureSections() {
  const y = window.scrollY
  starts = landmarks.map(node => node.getBoundingClientRect().top + y)
  syncSection()
}
function syncSection() {
  const y = window.scrollY
  const marker = y + window.innerHeight * .35
  let index = 0
  while (index < starts.length - 1 && starts[index + 1] <= marker) index++
  active.value = landmarks[index].id
  atTop.value = y <= 18
}

onMounted(() => {
  menuMedia = matchMedia('(max-width: 1030px)')
  resizeMenu()
  menuMedia.addEventListener('change', resizeMenu)
  landmarks = sections.map(({ id }) => document.getElementById(id)!)
  if (window.ResizeObserver) {
    sizes = new ResizeObserver(measureSections)
    for (const node of landmarks) sizes.observe(node)
  }
  // Keep the router's initial scroll instant until the enhanced stage has its final height.
  const hash = location.hash
  const footer = home.value!.querySelector('footer')!
  const target = [...landmarks, footer].find(node => `#${node.id}` === hash)
  nextTick(() => requestAnimationFrame(() => {
    if (!header.value) return
    if (target && location.hash === hash && history.state?.scrollPosition == null) {
      target.scrollIntoView({ behavior: 'instant' })
    }
    measureSections()
    stopWheel = settleWheel(landmarks, header.value, footer)
    ready.value = true
  }))
  measureSections()
  window.addEventListener('scroll', sizes ? syncSection : measureSections, { passive: true })
  window.addEventListener('resize', measureSections)
  document.addEventListener('pointerdown', closeOutside)
  document.addEventListener('focusin', closeOutside)
})
onUnmounted(() => {
  stopWheel?.()
  sizes?.disconnect()
  menuMedia.removeEventListener('change', resizeMenu)
  window.removeEventListener('scroll', sizes ? syncSection : measureSections)
  window.removeEventListener('resize', measureSections)
  document.removeEventListener('pointerdown', closeOutside)
  document.removeEventListener('focusin', closeOutside)
})
</script>

<template>
  <div class="corec-site" ref="home" :class="{ ready, playing, paused }">
    <a class="site-skip" href="#overview" target="_self">跳到主要内容</a>
    <header ref="header" class="masthead" :class="{ solid: !atTop || expanded }" @keydown.esc="dismissMenu">
      <div class="site-width masthead-bar">
        <a href="#overview" target="_self" class="wordmark" aria-label="CoreC 首页" @click="expanded = false">
          <img :src="logo" alt="" width="42" height="42"/>CoreC
        </a>
        <button class="site-icon menu-toggle" type="button" ref="menuButton" aria-controls="main-menu" :aria-expanded="expanded" :aria-label="expanded ? '收起菜单' : '展开菜单'" @click="expanded = !expanded">
          <Icon name="menu"/><Icon name="close"/>
        </button>
        <nav id="main-menu" aria-label="官网导航" :class="{ expanded }" :inert="compact && !expanded">
          <a v-for="item in sections" :key="item.id" :aria-current="active === item.id ? 'location' : undefined" :href="`#${item.id}`" target="_self" @click="expanded = false">{{ item.name }}</a>
        </nav>
        <div class="utilities">
          <button type="button" class="site-icon motion-control" :aria-label="paused ? '播放首页动效' : '暂停首页动效'" :title="paused ? '播放首页动效' : '暂停首页动效'" @click="paused = !paused">
            <Icon name="pause"/><Icon name="play"/>
          </button>
          <button type="button" class="site-icon appearance" aria-label="切换明暗主题" :aria-pressed="isDark" title="切换明暗主题" @click="switchTheme">
            <Icon class="sun" name="sun"/><Icon class="moon" name="moon"/>
          </button>
          <a class="site-icon github" :href="repo" target="_blank" rel="noopener" aria-label="CoreC GitHub 仓库" title="GitHub">
            <svg aria-hidden="true" viewBox="0 0 24 24" width="21" height="21" fill="currentColor">
              <path d="M12 .3C5.37.3 0 5.67 0 12.3c0 5.3 3.44 9.8 8.21 11.38.6.11.82-.26.82-.58l-.02-2.04c-3.34.72-4.04-1.61-4.04-1.61-.55-1.39-1.33-1.75-1.33-1.75-1.09-.75.08-.73.08-.73 1.2.08 1.84 1.24 1.84 1.24 1.07 1.83 2.81 1.3 3.49.99.11-.78.42-1.3.76-1.6-2.66-.3-5.46-1.33-5.46-5.93 0-1.31.47-2.38 1.24-3.22-.13-.3-.54-1.52.11-3.17 0 0 1.01-.32 3.3 1.23a11.48 11.48 0 0 1 6 0c2.29-1.55 3.3-1.23 3.3-1.23.65 1.65.24 2.87.12 3.17.77.84 1.23 1.91 1.23 3.22 0 4.61-2.81 5.62-5.48 5.92.43.38.81 1.11.81 2.23l-.02 3.29c0 .32.22.7.83.58A12 12 0 0 0 12 .3Z"/>
            </svg>
          </a>
          <a class="site-button download" :href="`${repo}/releases/latest`" target="_blank" rel="noopener">下载 CoreC <Icon name="down"/></a>
        </div>
      </div>
    </header>

    <main>
      <SignalStage :paused="paused" v-slot="{ trace }">
        <ProtocolFlow :trace="trace"/>
      </SignalStage>
      <RuleTuner/>
      <ControlFlow/>
      <DeliveryDemo/>

      <section id="deploy" tabindex="-1" class="chapter" aria-labelledby="deploy-title">
        <div class="sheet site-width deployment">
        <div class="deploy-intro">
          <div>
            <p class="site-kicker">部署与集成</p>
            <h2 class="site-title" id="deploy-title">独立运行，<br>也能嵌入你的应用。</h2>
          </div>
          <div class="blueprint" aria-hidden="true">
            <svg viewBox="0 0 460 160" fill="none">
              <path v-for="n in 8" :key="n" :d="`M0 ${n * 18}H50C120 ${n * 18} 124 80 204 80H256C336 80 340 ${n * 18} 410 ${n * 18}H460`" class="track" opacity=".24"/>
              <path v-for="n in [2, 5, 7]" :key="`flow-${n}`" :d="`M0 ${n * 18}H50C120 ${n * 18} 124 80 204 80H256C336 80 340 ${n * 18} 410 ${n * 18}H460`" class="spark" pathLength="100" :style="{ animationDelay: `${-n * .6}s` }"/>
              <path v-for="i in 4" :key="`ring-${i}`" d="M230 4 296 42V118L230 156 164 118V42Z" :transform="`translate(230 80) scale(${.58 + i * .104}) translate(-230 -80)`" class="track" :opacity=".56 - i * .1"/>
            </svg>
            <img :src="logo" alt="" width="100" height="100"/>
          </div>
        </div>
        <div class="modes">
          <div>
            <h3>独立服务</h3>
            <p class="site-body">把可执行文件放在边缘网关上。设备、点位、传输和规则，写在同一份 YAML 里。</p>
            <code>./corec -c config.yaml</code>
            <a class="text-link" :href="docs('guide/installation')">安装与部署 <Icon name="arrow"/></a>
          </div>
          <div>
            <h3>嵌入 Go 应用</h3>
            <p class="site-body">把采集和控制嵌入现有的 MES、SCADA 或网关软件。由宿主程序管理引擎的启停，沿用自己的界面。</p>
            <code>eng := engine.New()</code>
            <a class="text-link" :href="`${repo}/blob/main/core/engine.go`" target="_blank" rel="noopener">查看 Go 接口 <Icon name="external"/></a>
          </div>
        </div>
        <nav class="integrations" aria-label="系统集成">
          <a :href="docs('api/overview')">REST API</a><a :href="docs('api/websocket')">WebSocket</a>
          <a :href="docs('guide/mcp')">MCP</a><a href="https://dash.liusy.eu.org/" target="_blank" rel="noopener">Dashboard <Icon name="external"/></a>
        </nav>
        </div>
        <ChapterCue to="resources" label="查看文档与示例"/>
      </section>

      <section id="resources" class="chapter" tabindex="-1" aria-labelledby="docs-title">
        <div class="sheet site-width resources">
          <div>
            <img class="resource-mark" :src="logo" alt="" width="76" height="76"/>
            <h2 class="site-title" id="docs-title"><span>开始使用</span> CoreC</h2>
            <p class="site-body">手边没有 PLC？用仓库里的模拟器，在本机读到第一条数据。</p>
            <a class="text-link" :href="docs('guide/quickstart')">跟着示例做一次 <Icon name="arrow"/></a>
          </div>
          <div class="resource-index">
            <a v-for="item in resources" :key="item.name" :href="docs(item.link)">
              <h3>{{ item.name }}</h3><span>{{ item.text }}</span><Icon name="arrow"/>
            </a>
          </div>
        </div>
        <ChapterCue to="footer" label="前往页脚"/>
      </section>
    </main>

    <footer id="footer" class="site-footer" tabindex="-1">
      <div class="site-width">
        <div class="end-links">
          <span class="mantra" lang="en">Connect <i/> Collect <i/> Control</span>
          <a :href="repo" target="_blank" rel="noopener">GitHub <Icon name="external"/></a>
          <a :href="`${repo}-Dashboard`" target="_blank" rel="noopener">Dashboard 源码 <Icon name="external"/></a>
          <a :href="docs('license')">MIT 许可证</a>
          <a class="top-link" href="#overview" target="_self" aria-label="回到顶部"><Icon name="up"/></a>
        </div>
        <svg class="end-type" viewBox="0 0 1172 290" aria-hidden="true">
          <defs>
            <linearGradient id="signature" x1="0" y1="0" x2="1" y2=".3" gradientUnits="objectBoundingBox">
              <stop stop-color="#7554ef"/><stop offset=".3" stop-color="#2995fa"/>
              <stop offset=".66" stop-color="#03b8c2"/><stop offset="1" stop-color="#59d88f"/>
            </linearGradient>
            <path id="cc-letter" d="M273 100h-68c-7-29-29-44-62-44-45 0-74 33-74 89s29 89 74 89c33 0 55-16 62-45h68c-10 63-59 101-132 101C56 290 0 231 0 145S56 0 141 0c73 0 122 38 132 100Z"/>
          </defs>
          <g id="cc-signature" fill-rule="evenodd">
            <use href="#cc-letter"/>
            <path d="M397 65c68 0 112 44 112 112S465 290 397 290s-112-45-112-113S329 65 397 65Zm0 50c-30 0-48 24-48 62s18 63 48 63 48-25 48-63-18-62-48-62Z"/>
            <path d="M531 71h61v37c12-29 36-43 75-41v60c-44-5-72 9-72 56v102h-64Z"/>
            <path d="M890 194H737c3 35 22 49 51 49 20 0 33-8 40-20h60c-10 42-48 67-102 67-69 0-113-44-113-112 0-67 43-113 110-113 70 0 112 49 107 129Zm-153-41h91c-4-28-21-42-45-42s-41 13-46 42Z"/>
            <use href="#cc-letter" x="899"/>
          </g>
          <use class="signature-flow" href="#cc-signature" fill="url(#signature)"/>
        </svg>
      </div>
    </footer>
  </div>
</template>

<style src="./site.css"></style>
