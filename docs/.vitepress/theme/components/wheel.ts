// The first two screens fill the viewport; subsequent chapters clear the masthead.
export function wheelLanding(starts: number[], bar: number, height: number, pageHeight: number,
  y: number, delta: number) {
  if (!delta) return y
  const room = Math.max(1, height - bar)
  let previous = 0
  for (let i = 0; i < starts.length; i++) {
    const top = Math.min(starts[i] - (i < 2 ? 0 : bar), pageHeight - height)
    if (y < top - 1) return delta > 0 ? top : previous

    // Show the rest of a tall chapter before crossing its boundary. An unpinned
    // intro also needs to clear the header at the start of the Dashboard.
    const next = starts[i + 1] ?? pageHeight
    const end = Math.max(top, next - height + (i === 0 && next > height ? bar : 0))
    if (y <= end + 1) {
      if (delta < 0) return y > top + 1 ? Math.max(top, y - room) : previous
      if (y < end - 1) return Math.min(end, y + room)
    }
    previous = end
  }
  return previous
}

const gestureGap = 180

export function settleWheel(landmarks: HTMLElement[], header: HTMLElement, footer: HTMLElement) {
  const controller = new AbortController()
  const { signal } = controller
  const nodes = [...landmarks, footer]
  const motion = window.matchMedia('(prefers-reduced-motion: no-preference)')
  let direction = 0, nextGesture = 0, frame = 0, target = 0

  function reset() {
    window.cancelAnimationFrame(frame)
    frame = direction = 0
  }
  function travel(from: number) {
    const distance = target - from
    const start = performance.now()
    const duration = Math.min(560, 220 + 10 * Math.sqrt(Math.abs(distance)))
    let expected: number | undefined
    function move(now: number) {
      // Let a focus change or an external scroll take over rather than fighting it.
      if (expected !== undefined && Math.abs(window.scrollY - expected) > 1) return reset()
      const t = motion.matches ? Math.max(0, Math.min(1, (now - start) / duration)) : 1
      // One viewport, one curve: respond on the first frame and coast to zero velocity.
      const eased = t * (.4 + t * (2.2 - 1.6 * t))
      expected = t === 1 ? target : from + distance * eased
      window.scrollTo({ top: expected, behavior: 'instant' })
      frame = t < 1 ? window.requestAnimationFrame(move) : 0
      // A busy main thread can deliver input from this transition after its last frame.
      if (t === 1) nextGesture = Math.max(nextGesture, performance.now())
    }
    if (!motion.matches || Math.abs(distance) <= 1) window.scrollTo({ top: target, behavior: 'instant' })
    else frame = window.requestAnimationFrame(move)
  }
  function wheel(event: WheelEvent) {
    if (!event.cancelable || event.defaultPrevented || event.ctrlKey || event.metaKey || event.altKey || event.shiftKey ||
        Math.abs(event.deltaX) >= Math.abs(event.deltaY) ||
        (event.target instanceof Element && event.target.closest('dialog, #main-menu.expanded'))) return

    // Act on the first tick, not the distance travelled. The rest of the gesture
    // (including trackpad inertia) must not restart the transition.
    event.preventDefault()
    const sign = Math.sign(event.deltaY)
    const continuation = sign === direction && (frame || event.timeStamp < nextGesture)
    nextGesture = performance.now() + gestureGap
    if (continuation) return

    const y = window.scrollY
    const starts = nodes.map(node => node.getBoundingClientRect().top + y)
    const doc = document.documentElement
    // Reversing even before the first animation frame returns to the departure stop.
    target = wheelLanding(starts, header.offsetHeight, doc.clientHeight, doc.scrollHeight, frame ? target : y, sign)
    reset()
    direction = sign
    travel(y)
  }
  window.addEventListener('wheel', wheel, { passive: false, signal })
  for (const event of ['pointerdown', 'touchstart', 'keydown', 'resize', 'pagehide', 'hashchange', 'popstate']) {
    window.addEventListener(event, reset, { passive: true, signal })
  }
  document.addEventListener('visibilitychange', reset, { signal })
  return () => { reset(); controller.abort() }
}
