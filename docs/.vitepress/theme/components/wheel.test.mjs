import assert from 'node:assert/strict'
import test from 'node:test'
import { settleWheel, wheelLanding } from './wheel.ts'

// Two screens in the opening, two normal chapters, then a short footer.
const starts = [0, 900, 1800, 2632, 3464]
const land = (y, delta) => wheelLanding(starts, 68, 900, 3930, y, delta)

test('the first tick moves exactly one screen in either direction, irrespective of magnitude', () => {
  const stops = [0, 900, 1732, 2564, 3030]
  for (const delta of [.5, 1, 3, 100, 120, 4096]) {
    for (let i = 1; i < stops.length; i++) {
      const a = stops[i - 1], b = stops[i]
      assert.equal(land(a, delta), b)
      assert.equal(land(b, -delta), a)
    }
  }
})

test('the first and last stop do not wrap, zero input does not move', () => {
  assert.equal(land(0, -1), 0)
  assert.equal(land(3030, 1), 3030)
  assert.equal(land(1800, 0), 1800)
})

test('between stops, move to the next edge in the requested direction', () => {
  assert.equal(land(2380, -1), 1732)
  assert.equal(land(1800, 1), 2564)
  assert.equal(land(1731.75, 1), 2564)
  assert.equal(land(1732.25, -1), 900)
})

test('an expanded example is readable from both directions before leaving the chapter', () => {
  const expanded = (y, delta) => wheelLanding([0, 900, 1800, 2893.25, 3725.25], 68, 900, 4191, y, delta)
  assert.equal(expanded(1732, 1), 1993.25)
  assert.equal(expanded(1852, 4096), 1993.25)
  assert.equal(expanded(1993, 1), 2825.25)
  assert.equal(expanded(2825, -1), 1993.25)
  assert.equal(expanded(1993, -1), 1732)
  assert.equal(expanded(1732, -1), 900)
})

test('a short viewport shows the end of the unpinned introduction', () => {
  const short = (y, delta) => wheelLanding([0, 624, 1222, 1764], 68, 480, 2100, y, delta)
  assert.equal(short(0, 1), 212)
  assert.equal(short(212, 1), 624)
  assert.equal(short(624, -1), 212)
  assert.equal(short(212, -1), 0)
})

test('even a large wheel impulse cannot skip a page of long content or a tall footer', () => {
  const step = (y, delta) => wheelLanding([0, 900, 1800, 4500], 68, 900, 5800, y, delta)
  const path = [1732, 2564, 3396, 3600, 4432, 4900]
  for (const y of path.slice(0, -1)) assert.equal(step(y, 4096), path[path.indexOf(y) + 1])
  assert.equal(step(4900, -1), 4432)
  assert.equal(step(4432, -1), 3600)
  assert.equal(step(3600, -1), 2768)
})

function wheelFixture(t) {
  let now = 0, id = 0
  t.mock.method(performance, 'now', () => now)
  const frames = new Map()
  const view = Object.assign(new EventTarget(), {
    scrollY: 900,
    matchMedia: () => ({ matches: true }),
    requestAnimationFrame(fn) { frames.set(++id, fn); return id },
    cancelAnimationFrame(key) { frames.delete(key) },
    scrollTo({ top }) { this.scrollY = Math.round(top) },
  })
  function step(ms) {
    assert.equal(frames.size, 1)
    const [key, fn] = frames.entries().next().value
    frames.delete(key)
    now = ms
    fn(now)
  }
  globalThis.window = view
  globalThis.document = Object.assign(new EventTarget(), { documentElement: { clientHeight: 900, scrollHeight: 3930 } })
  globalThis.Element = class {}
  t.after(() => {
    delete globalThis.window
    delete globalThis.document
    delete globalThis.Element
  })
  const nodes = starts.map(y => ({ getBoundingClientRect: () => ({ top: y - view.scrollY }) }))
  const stop = settleWheel(nodes.slice(0, -1), { offsetHeight: 68 }, nodes.at(-1))
  function send(type, time, deltaY = 0, received = time) {
    now = received
    const event = new Event(type, { cancelable: true })
    Object.defineProperty(event, 'timeStamp', { value: time })
    view.dispatchEvent(Object.assign(event, { deltaX: 0, deltaY }))
    return event.defaultPrevented
  }
  return { frames, view, step, send, stop }
}

test('one gesture starts once, reverses immediately and releases after interruption', t => {
  const { frames, view, step, send, stop } = wheelFixture(t)
  assert.ok(send('wheel', 0, 1))
  step(30)
  assert.ok(view.scrollY > 900 && view.scrollY < 1732)
  send('wheel', 30, 2500)
  step(220)
  send('wheel', 230, 1)
  step(600)
  assert.equal(view.scrollY, 1732)
  send('wheel', 245, 1, 610)
  assert.equal(frames.size, 0)
  send('wheel', 850, 1)
  step(970)
  assert.ok(view.scrollY > 1732 && view.scrollY < 2564)
  send('wheel', 980, -1)
  step(1500)
  assert.equal(view.scrollY, 1732)
  send('wheel', 1510, -1)
  step(1610)
  view.scrollY = 1200
  step(1710)
  assert.equal(view.scrollY, 1200)
  assert.equal(frames.size, 0)
  send('wheel', 2000, -1)
  send('pointerdown', 2010)
  assert.equal(frames.size, 0)
  stop()
  assert.equal(send('wheel', 2050, 1), false)
})

test('ticks queued before landing cannot start another chapter when delivered late', t => {
  const { frames, view, step, send, stop } = wheelFixture(t)
  send('wheel', 0, 100, 340)
  step(500)
  send('wheel', 400, 120, 630)
  step(930)
  assert.equal(view.scrollY, 1732)
  assert.ok(send('wheel', 830, 100, 1260))
  assert.equal(frames.size, 0)
  send('wheel', 1290, -1)
  step(1850)
  assert.equal(view.scrollY, 900)
  // A new notch just after an uninterrupted landing needs no extra cooldown.
  send('wheel', 1860, -1)
  step(2420)
  assert.equal(view.scrollY, 0)
  stop()
})
