import { computed, inject, onMounted, onUnmounted, provide, ref, shallowRef } from 'vue'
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
    // Each instant step of a wheel transition can emit scrollend. Only resume
    // the decorative paths once the viewport has actually come to rest.
    let resume = 0
    const rest = () => page.removeAttribute('data-scrolling')
    function scroll() {
      page.toggleAttribute('data-scrolling', true)
      window.clearTimeout(resume)
      resume = window.setTimeout(rest, 100)
    }
    document.addEventListener('scroll', scroll, { passive: true })
    dispose = () => {
      document.removeEventListener('scroll', scroll)
      window.clearTimeout(resume)
      observer?.disconnect()
      media.removeEventListener('change', sync)
      document.removeEventListener('visibilitychange', sync)
    }
  })
  onUnmounted(() => dispose?.())
  return { paused, playing, logo }
}
