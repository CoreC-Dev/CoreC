import assert from 'node:assert/strict'
import test from 'node:test'
import { wheelLanding } from './wheel.ts'

// Two screens in the opening, two normal chapters, then a short footer.
const starts = [0, 900, 1800, 2632, 3464]
const land = (from, y, delta = y - from) => wheelLanding(starts, 68, 900, 3930, from, y, delta)

test('one wheel tick aligns each screen in both directions, including the footer', () => {
  const stops = [0, 900, 1732, 2564, 3030]
  for (let i = 1; i < stops.length; i++) {
    const a = stops[i - 1], b = stops[i]
    assert.equal(land(a, a + 80), b)
    assert.equal(land(b, b - 100), a)
  }
})

test('a burst can cross chapters; a residual tick does not start another transition', () => {
  assert.equal(land(0, 1690), 1732)
  assert.equal(land(2564, 903), 900)
  assert.equal(land(1732, 1734), 1732)
  assert.equal(land(1732, 1730), 1732)
})

test('reversing before arrival returns to the previous chapter', () => {
  assert.equal(land(2380, 2260), 1732)
  assert.equal(land(1800, 1920), 2564)
  assert.equal(land(2410, 2500, -120), 1732)
  assert.equal(land(1820, 1810, 120), 2564)
})

test('expanded chapters allow continuous reading, including both edges', () => {
  const expanded = (from, y) => wheelLanding([0, 900, 1800, 2893.25, 3725.25], 68, 900, 4191,
    from, y, y - from)
  assert.equal(expanded(1732, 1852), 1852)
  assert.equal(expanded(1852, 2152), 1993.25)
  assert.equal(expanded(1993, 2113), 2825.25)
  assert.equal(expanded(2825, 2705), 1993.25)
  assert.equal(expanded(1993, 1873), 1873)
  assert.equal(expanded(1873, 1600), 1732)
})

test('a short viewport can reach the end of the unpinned introduction', () => {
  const short = (from, y) => wheelLanding([0, 624, 1222, 1764], 68, 480, 2100, from, y, y - from)
  assert.equal(short(0, 120), 120)
  assert.equal(short(120, 360), 212)
  assert.equal(short(212, 452), 624)
  assert.equal(short(624, 384), 212)
})
