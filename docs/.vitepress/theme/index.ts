import DefaultTheme from 'vitepress/theme'
import type { Theme } from 'vitepress'
import DiagramFrame from './components/DiagramFrame.vue'
import './style.css'

export default {
  extends: DefaultTheme,
  enhanceApp({ app, router }) {
    app.component('DiagramFrame', DiagramFrame)
    if (typeof document === 'undefined') return

    // VitePress owns loading, error pages, focus and history. Never delay a route for motion.
    let pending: { home: HTMLElement; to: string } | undefined
    router.onBeforePageLoad = to => {
      const home = document.querySelector<HTMLElement>('.corec-site.ready')
      if (!home) return
      pending = { home, to }
      home.setAttribute('aria-busy', 'true')
    }
    router.onAfterRouteChange = to => {
      // A superseded import may finish after a newer link has been followed.
      if (pending?.to !== to) return
      const { home } = pending
      pending = undefined
      home.removeAttribute('aria-busy')
      if (!home.isConnected && home.classList.contains('playing')) {
        document.querySelector('.VPContent')?.classList.add('cc-arrival')
      }
    }
  }
} satisfies Theme
