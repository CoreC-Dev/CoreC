import { computed, inject, onMounted, onUnmounted, provide, ref, shallowRef, watch } from 'vue'
import type { ComputedRef, InjectionKey, Ref } from 'vue'
import { withBase } from 'vitepress'

const mark: InjectionKey<ComputedRef<string>> = Symbol('CoreC mark')
export const useMark = () => inject(mark)!

// A move, unlike pointerenter, requires more than scrolling a row under a parked mouse.
export function useChoice<T>(initial: T) {
  const current = shallowRef<T>(initial)
  let timer: number | undefined
  function cancel() {
    window.clearTimeout(timer)
    timer = undefined
  }
  onUnmounted(cancel)
  function choose(value: T) {
    function activate() {
      cancel()
      current.value = value
    }
    return {
      'aria-pressed': current.value === value,
      onPointermove(event: PointerEvent) {
        if (event.pointerType !== 'mouse' || event.buttons || timer !== undefined || current.value === value) return
        if (!matchMedia('(any-hover: hover) and (any-pointer: fine)').matches) return
        const y = window.scrollY
        const button = event.currentTarget as HTMLElement
        timer = window.setTimeout(() => {
          timer = undefined
          if (!document.hidden && window.scrollY === y && button.matches(':hover')) activate()
        }, 115)
      },
      onPointerleave: cancel, onPointercancel: cancel, onPointerdown: cancel,
      onKeydown: cancel, onClick: activate,
    }
  }
  return { current, choose }
}

// Only the artwork and copy follow the spring. The browser owns scrolling, focus and anchors.
function followScroll(root: HTMLElement, playing: Ref<boolean>) {
  const layers = new Set<HTMLElement>()
  // The two diagrams share a measured scroll timeline. Keep their coordinate
  // system fixed and let the surrounding text trail the moving junction.
  const targets = root.querySelectorAll<HTMLElement>(
    'main > .chapter > .sheet, .network-story .sheet > :not(.atlas, .topology)',
  )
  const near = window.IntersectionObserver && new IntersectionObserver(entries => {
    for (const entry of entries) {
      const layer = entry.target as HTMLElement
      if (entry.isIntersecting) layers.add(layer)
      else { layers.delete(layer); layer.style.transform = '' }
    }
  }, { rootMargin: '120px 0px' })
  for (const target of targets) {
    if (near) near.observe(target)
    else layers.add(target)
  }
  let y = window.scrollY, frame = 0, last = 0, offset = 0, velocity = 0
  function step(now: number) {
    frame = 0
    const dt = Math.max(0, Math.min((now - last) / 1000, .05))
    last = now
    const delta = window.scrollY - y
    y = window.scrollY
    const limit = Math.min(54, window.innerHeight * .065)
    if (!playing.value || !layers.size || Math.abs(delta) > window.innerHeight * .65) {
      offset = velocity = 0
    } else {
      // Critically damped return, independent of display refresh rate.
      const rate = 19, decay = Math.exp(-rate * dt)
      const impulse = (velocity + rate * offset) * dt
      offset = Math.max(-limit, Math.min(limit, (offset + impulse) * decay + delta * .34))
      velocity = (velocity - rate * impulse) * decay
    }
    if (Math.abs(offset) > .1 || Math.abs(velocity) > 2) frame = requestAnimationFrame(step)
    else offset = velocity = 0
    root.toggleAttribute('data-drifting', Boolean(frame))
    const shift = frame ? `translate3d(0,${offset.toFixed(2)}px,0)` : ''
    for (const layer of layers) layer.style.transform = shift
  }
  function move() {
    if (frame) return
    if (!playing.value) { y = window.scrollY; return }
    last = performance.now()
    frame = requestAnimationFrame(step)
  }
  function reset() {
    cancelAnimationFrame(frame)
    frame = offset = velocity = 0
    root.removeAttribute('data-drifting')
    y = window.scrollY
    for (const layer of layers) layer.style.transform = ''
  }
  const stop = watch(playing, reset)
  window.addEventListener('resize', reset)
  window.addEventListener('scroll', move, { passive: true })
  return () => {
    stop()
    near?.disconnect()
    cancelAnimationFrame(frame)
    window.removeEventListener('resize', reset)
    window.removeEventListener('scroll', move)
  }
}

export function useHomeMotion(root: Ref<HTMLElement | undefined>) {
  const paused = ref(false)
  const allowed = ref(false)
  const playing = computed(() => allowed.value && !paused.value)
  const logo = computed(() => withBase(playing.value ? '/logo-animated.svg' : '/logo.svg'))
  provide(mark, logo)
  let dispose: (() => void) | undefined
  onMounted(() => {
    const page = root.value!
    const media = matchMedia('(prefers-reduced-motion: no-preference)')
    const sync = () => { allowed.value = media.matches && !document.hidden }
    sync()
    media.addEventListener('change', sync)
    document.addEventListener('visibilitychange', sync)
    const observer = window.IntersectionObserver && new IntersectionObserver(entries => {
      for (const entry of entries) entry.target.toggleAttribute('data-awake', entry.isIntersecting)
    }, { rootMargin: '-68px 0px -1px' })
    for (const target of page.querySelectorAll('.sequence, .chapter, .site-footer')) {
      if (observer) observer.observe(target)
      else target.setAttribute('data-awake', '')
    }
    const release = followScroll(page, playing)
    dispose = () => {
      release()
      observer?.disconnect()
      media.removeEventListener('change', sync)
      document.removeEventListener('visibilitychange', sync)
    }
  })
  onUnmounted(() => dispose?.())
  return { paused, playing, logo }
}
