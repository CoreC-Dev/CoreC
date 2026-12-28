const intentThreshold = 12

// A tall chapter has a continuous reading range, not just a snap point.
export function wheelLanding(starts: number[], bar: number, height: number, pageHeight: number,
  from: number, y: number, delta: number) {
  const direction = Math.sign(delta)
  const intent = Math.abs(delta) >= intentThreshold
  let target = y, distance = Infinity
  for (let i = 0; i < starts.length; i++) {
    // The hero and Dashboard align to the viewport. A tall, unpinned intro
    // can scroll until the next screen's header clearance is visible.
    const top = Math.min(starts[i] - (i < 2 ? 0 : bar), pageHeight - height)
    const next = starts[i + 1] ?? pageHeight
    const bottom = Math.max(top, next - height + (i === 0 && next > height ? bar : 0))
    const nearest = Math.max(top, Math.min(y, bottom))
    if (from >= top - 1 && from <= bottom + 1) {
      if (direction > 0 && from < bottom - 1) return nearest
      if (direction < 0 && from > top + 1) return nearest
    }
    // Tiny residual trackpad deltas should not advance another screen.
    const edge = !intent ? nearest : direction > 0 ? top : bottom
    if (intent && (edge - from) * direction <= 1) continue
    const gap = Math.abs(edge - y)
    if (gap < distance) { distance = gap; target = edge }
  }
  return target
}

// Follow native wheel travel, including trackpad inertia. Other inputs never arm a landing.
export function settleWheel(landmarks: HTMLElement[], header: HTMLElement, footer: HTMLElement) {
  const controller = new AbortController()
  const options = { passive: true, signal: controller.signal }
  let last = window.scrollY, from = last, delta = 0, timer = 0
  let landing: number | undefined

  function cancel() {
    window.clearTimeout(timer)
    timer = delta = 0
    landing = undefined
  }
  function settle() {
    const y = window.scrollY
    const starts = [...landmarks, footer].map(node => node.getBoundingClientRect().top + y)
    const doc = document.documentElement
    const top = wheelLanding(starts, header.getBoundingClientRect().height, doc.clientHeight, doc.scrollHeight, from, y, delta)
    timer = 0
    if (Math.abs(top - y) < 1) return cancel()
    landing = top
    window.scrollTo({ top })
  }
  function schedule() {
    window.clearTimeout(timer)
    timer = window.setTimeout(settle, 110)
  }
  function wheel(event: WheelEvent) {
    if (event.defaultPrevented || event.ctrlKey || event.metaKey || event.altKey || event.shiftKey ||
        Math.abs(event.deltaX) >= Math.abs(event.deltaY) ||
        (event.target instanceof Element && event.target.closest('dialog, #main-menu.expanded'))) return
    // A native smooth scroll can keep running through an opposite wheel tick.
    if (landing !== undefined) {
      window.scrollTo({ top: window.scrollY, behavior: 'instant' })
      landing = undefined
    }
    // The compositor may still be travelling in the old direction on this frame.
    const sign = Math.sign(event.deltaY)
    if (Math.sign(delta) !== sign) {
      from = last
      delta = 0
    }
    delta += event.deltaMode === WheelEvent.DOM_DELTA_PIXEL ? event.deltaY : sign * intentThreshold
    schedule()
  }
  function scroll() {
    last = window.scrollY
    if (landing !== undefined && Math.abs(landing - last) <= 1) cancel()
    if (timer) schedule()
  }
  window.addEventListener('wheel', wheel, options)
  window.addEventListener('scroll', scroll, options)
  for (const event of ['pointerdown', 'touchstart', 'keydown', 'hashchange', 'popstate', 'resize', 'pagehide']) {
    window.addEventListener(event, cancel, options)
  }
  document.addEventListener('visibilitychange', cancel, options)
  return () => { cancel(); controller.abort() }
}
