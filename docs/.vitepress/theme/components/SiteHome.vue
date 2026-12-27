<script setup lang="ts">
import { nextTick, onMounted, onUnmounted, ref } from 'vue'
import { useData, withBase } from 'vitepress'
import SignalStage from './SignalStage.vue'
import DeliveryDemo from './DeliveryDemo.vue'
import Icon from './SiteIcon.vue'

const { isDark } = useData()
const repo = 'https://github.com/CoreC-Dev/CoreC'
const sections = [
  { id: 'overview', name: '概览' },
  { id: 'dashboard', name: '控制台' },
  { id: 'engine', name: '工作原理' },
  { id: 'resources', name: '文档' },
]
const resources = [
  { name: '使用指南', text: '接入你的第一台设备', link: 'guide/introduction' },
  { name: '配置参考', text: '驱动、点位、传输和规则', link: 'config/global' },
  { name: 'API 参考', text: 'REST 和 WebSocket', link: 'api/overview' },
  { name: '架构设计', text: '从采集调度到数据分发', link: 'architecture/overview' },
  { name: 'MCP 服务', text: '让助手查询点位和告警，默认只读', link: 'guide/mcp' },
]
const docs = (route: string) => withBase(`/${route}.html`)

const expanded = ref(false)
const menuButton = ref<HTMLButtonElement>()
const active = ref('overview')
const header = ref<HTMLElement>()
const atTop = ref(true)

function dismissMenu() {
  if (!expanded.value) return
  expanded.value = false
  menuButton.value?.focus()
}
function closeOutside(event: Event) {
  if (!header.value?.contains(event.target as Node)) expanded.value = false
}
let landmarks: HTMLElement[] = []
function syncSection() {
  const marker = window.innerHeight * .35
  const bounds = landmarks.map(node => node.getBoundingClientRect())
  let index = 0
  while (index < bounds.length - 1 && bounds[index + 1].top <= marker) index++
  active.value = landmarks[index].id
  atTop.value = bounds[0].top >= -18
}

onMounted(() => {
  landmarks = sections.map(({ id }) => document.getElementById(id)!)
  // VitePress measures the static layout before SignalStage enables sticky scrolling.
  const target = landmarks.find(node => `#${node.id}` === location.hash)
  if (target && history.state?.scrollPosition == null) {
    nextTick(() => requestAnimationFrame(() => {
      if (target.isConnected) target.scrollIntoView({ behavior: 'instant' })
    }))
  }
  syncSection()
  window.addEventListener('scroll', syncSection, { passive: true })
  window.addEventListener('resize', syncSection)
  document.addEventListener('pointerdown', closeOutside)
  document.addEventListener('focusin', closeOutside)
})
onUnmounted(() => {
  window.removeEventListener('scroll', syncSection)
  window.removeEventListener('resize', syncSection)
  document.removeEventListener('pointerdown', closeOutside)
  document.removeEventListener('focusin', closeOutside)
})
</script>

<template>
  <div class="corec-site">
    <a class="site-skip" href="#overview" target="_self">跳到主要内容</a>
    <header ref="header" class="masthead" :class="{ solid: !atTop || expanded }" @keydown.esc="dismissMenu">
      <div class="site-width masthead-bar">
        <a href="#overview" target="_self" class="wordmark" aria-label="CoreC 首页" @click="expanded = false">
          <img :src="withBase('/favicon.svg')" alt="" width="42" height="42"/>CoreC
        </a>
        <button class="site-icon menu-toggle" type="button" ref="menuButton" aria-controls="main-menu" :aria-expanded="expanded" :aria-label="expanded ? '收起菜单' : '展开菜单'" @click="expanded = !expanded">
          <Icon :name="expanded ? 'close' : 'menu'"/>
        </button>
        <nav id="main-menu" aria-label="官网导航" :class="{ expanded }">
          <a v-for="item in sections" :key="item.id" :aria-current="active === item.id ? 'location' : undefined" :href="`#${item.id}`" target="_self" @click="expanded = false">{{ item.name }}</a>
        </nav>
        <div class="utilities">
          <button type="button" class="site-icon appearance" aria-label="切换明暗主题" title="切换明暗主题" @click="isDark = !isDark">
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
      <SignalStage v-slot="{ sample }">
        <section id="engine" tabindex="-1" aria-labelledby="engine-title">
          <div class="site-width principle">
            <h2 class="site-title" id="engine-title">
              寄存器里是 {{ Math.round(sample.value * 10) }}。<br/>
              换算后是 <span>{{ sample.value }} {{ sample.unit }}</span>。
            </h2>
            <div>
              <p class="site-body">CoreC 通过 Modbus、Siemens S7 或 OPC UA 读取设备数据。这个模拟点位配置了 0.1 的换算系数。</p>
              <p class="site-body">在 YAML 里设好采集间隔和告警条件，用 MQTT 或 HTTP 发送读数。写回设备前，CoreC 会检查点位的写保护和数据类型。</p>
              <div class="site-actions">
                <a class="text-link" :href="docs('config/drivers')">点位配置 <Icon name="arrow"/></a>
                <a class="text-link" :href="docs('api/data')">读写接口 <Icon name="arrow"/></a>
              </div>
            </div>
          </div>
          <DeliveryDemo v-bind="sample"/>
        </section>
      </SignalStage>

      <section id="resources" tabindex="-1" aria-labelledby="docs-title">
        <div class="site-width site-section resources">
          <div>
            <h2 class="site-title" id="docs-title">文档</h2>
            <p class="site-body">手边没有 PLC？用仓库里的模拟器，在本机读到第一条数据。</p>
            <a class="text-link" :href="docs('guide/quickstart')">跟着示例做一次 <Icon name="arrow"/></a>
          </div>
          <div class="resource-index">
            <a v-for="item in resources" :key="item.name" :href="docs(item.link)">
              <h3>{{ item.name }}</h3><span>{{ item.text }}</span><Icon name="arrow"/>
            </a>
          </div>
        </div>
      </section>
    </main>

    <footer class="site-footer">
      <div class="site-width">
        <div class="end-links">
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
