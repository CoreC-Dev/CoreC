// A cross-section of the ribbon contracts to one measured line. Coordinates are
// relative to the drawing surface so the same shape can be used in the SSR SVG.
export function strand(x: number, z: number, time: number, compact: boolean) {
  const s = Math.sin
  const phase = z * 3.7 + time
  const drift = .019 * s(phase) + .012 * s(time * 1.7 - z)
  const left = (x - .074 - .162 * z - drift) / (.11 + z * .034)
  const right = (x - .785 - .168 * z + drift) / (.127 - z * .045)
  const swell = .095 * s(x * 7.1 + phase) + .055 * s(x * 13 - z * 4 + time * .63)
  const y = .716 + swell + .041 * s(x * 14.8 + z * 9.4 + time) -
    (.38 - .24 * z) * Math.exp(-left * left) - (.15 + .2 * z) * Math.exp(-right * right)
  const compactY = .704 + (y - .65) * .48
  if (compact) return compactY
  // Leave breathing room around the center of the masthead as the crests drift.
  const center = Math.exp(-(((x - .5) / .205) ** 4))
  return y + center * (.185 - .56 * (y - .47))
}

export function samples(values: number[], min: number, max: number) {
  return values.map(v => (max - v) / (max - min))
}

export function pathFor(values: number[]) {
  return values.map((y, i) => `${i ? 'L' : 'M'}${(i * 1000 / (values.length - 1)).toFixed(1)} ${(y * 400).toFixed(1)}`).join('')
}

const colors = ['#6841ea', '#5482ff', '#05c4ee', '#0489ed', '#42c9d7', '#01bd95', '#3ac888', '#b6de60']

// Paint in CSS pixels. The chart is a DOM element, so its axes and hit targets
// stay sharp and operable even when Canvas is unavailable.
export function paintSignal(ctx: CanvasRenderingContext2D, width: number, height: number,
  plot: DOMRect, values: number[], progress: number, time: number, dark: boolean, pointer: number) {
  ctx.clearRect(0, 0, width, height)
  const flow = 1 - progress
  const compact = width < 710 || width / height < .98
  const x0 = plot.x * progress
  const w = width * flow + plot.width * progress
  const count = values.length - 1
  const segments = count * Math.max(4, Math.ceil(w / (count * 6)))
  const strands = compact ? 56 : 86
  const unit = Math.min(1.3, Math.max(.68, width / 1400))
  const spectrum = ctx.createLinearGradient(x0, 0, x0 + w, 0)
  colors.forEach((color, i) => spectrum.addColorStop(i / (colors.length - 1), color))
  const positions = Array.from({ length: segments + 1 }, (_, i) => {
    const x = i / segments
    const n = Math.min(count - 1, Math.floor(x * count))
    const y = values[n] + (values[n + 1] - values[n]) * (x * count - n)
    return { x, px: x0 + w * x, py: (plot.y + y * plot.height) * progress }
  })
  const curve = (i: number, z: number) => {
    const { x, py } = positions[i]
    const t = time + pointer * (x - .5)
    return py + strand(x, z, t, compact) * height * flow
  }
  ctx.lineJoin = 'round'
  ctx.lineCap = 'round'
  // A single strand remains opaque as the bundle narrows. At the hand-off
  // its vertices are identical to those in the SVG, even in reverse.
  const lead = Math.min(1, progress * 1.7)
  if (lead) {
    ctx.beginPath()
    for (let i = 0; i <= segments; i++) ctx.lineTo(positions[i].px, curve(i, .5))
    ctx.strokeStyle = spectrum
    ctx.lineWidth = 2.5
    ctx.globalAlpha = lead
    ctx.stroke()
    ctx.globalAlpha = 1
  }
  if (!flow) return
  ctx.globalCompositeOperation = dark ? 'lighter' : 'source-over'
  for (let j = 0; j <= strands; j++) {
    const z = j / strands
    ctx.beginPath()
    for (let i = 0; i <= segments; i++) ctx.lineTo(positions[i].px, curve(i, z))
    // Alternating bands of translucent glass, hairline contours and light.
    const glint = Math.pow(Math.cos(z * 10 + time * .55), 8)
    ctx.strokeStyle = j % 17 === 8 ? '#fff' : spectrum
    ctx.lineWidth = unit * (1 + glint * .72) + progress
    ctx.globalAlpha = (.23 + glint * .51) * flow * (dark ? .53 : 1)
    ctx.stroke()
    if (j % 3 === 0) {
      ctx.globalAlpha = (.041 + glint * .14) * flow * (dark ? .38 : 1)
      ctx.strokeStyle = spectrum
      ctx.lineWidth = unit * (19 + 12 * glint) * flow + .1
      ctx.stroke()
    }
    if (j % 7 === 0) {
      const i = Math.floor(((j * .618 + time * (.27 + z * .18)) % 1) * segments)
      const { px } = positions[i]
      const py = curve(i, z)
      ctx.globalAlpha = flow
      ctx.beginPath()
      ctx.arc(px, py, unit * 2.5, 0, Math.PI * 2)
      ctx.fillStyle = '#fff'
      ctx.fill()
    }
  }
  ctx.globalCompositeOperation = 'source-over'
  ctx.globalAlpha = 1
}
