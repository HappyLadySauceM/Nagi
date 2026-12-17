import { useReducedMotion } from 'motion/react'
import { useEffect, useRef } from 'react'

export function Orb({ phase }: { phase: string }) {
  const ref = useRef<HTMLCanvasElement>(null)
  const reduced = useReducedMotion()
  const staticPhase = reduced ? phase : null
  const mode = useRef(phase)
  useEffect(() => {
    mode.current = phase
  }, [phase])
  useEffect(() => {
    const canvas = ref.current
    const ctx = canvas?.getContext('2d')
    if (!canvas || !ctx) return
    const scale = Math.min(2, window.devicePixelRatio || 1)
    canvas.width = canvas.height = 360 * scale
    ctx.setTransform(scale, 0, 0, scale, 180 * scale, 180 * scale)
    const points = Array.from({ length: 60 }, (_, i) =>
      Array.from({ length: 66 }, (_, j) => {
        const lat = Math.PI * ((j + 0.5) / 66 - 0.5)
        return { lat, lon: (i * Math.PI) / 30, y: Math.sin(lat), r: Math.cos(lat) }
      }),
    ).flat()
    let frame = 0,
      t = 0,
      last = 0,
      speed = 0,
      pulse = 0,
      hover = 0
    let previous = mode.current
    function render(now: number) {
      if (!ctx || !canvas) return
      const state = mode.current
      const idle = ['idle', 'offline', 'error'].includes(state)
      const dt = Math.min(50, now - last)
      last = now
      speed += ((idle ? 0.00012 : 0.00063) - speed) * 0.08
      hover += (Number(canvas.matches(':hover')) - hover) * 0.09
      t += dt * (speed + 0.00032 * hover)
      if (previous !== state) {
        pulse = 1
        previous = state
      }
      pulse *= 0.955
      const wave = state === 'generation.started'
      const rings = state === 'memory.recall.started' || state === 'learning.updated'
      const tone = state === 'error' ? 9 : state === 'offline' ? 216 : wave ? 226 : 197
      ctx.clearRect(-180, -180, 360, 360)
      const light = document.documentElement.classList.contains('dark') ? 70 : 44
      const glow = ctx.createRadialGradient(0, 0, 12, 0, 0, 173)
      glow.addColorStop(0, 'hsla(' + tone + ',95%,62%,.11)')
      glow.addColorStop(0.62, 'hsla(' + (tone + 29) + ',97%,60%,.14)')
      glow.addColorStop(1, 'hsla(' + tone + ',99%,60%,0)')
      ctx.fillStyle = glow
      ctx.fillRect(-180, -180, 360, 360)
      for (const p of points) {
        const theta = p.lon + t + 0.62 * Math.sin(p.lat * 3 + t * 2) + p.y * 0.4
        const ripples = Math.cos(5 * p.lon + 3 * p.lat + t * 4)
        const radius =
          (111 +
            hover * 9 +
            Math.sin(t * 4) * 4 +
            (wave ? 11 : 5) * ripples +
            (rings ? 10 * Math.sin(p.lat * 16 + t) : 0)) *
          (1 + pulse * (state === 'message.received' ? -0.22 : 0.14))
        const x = Math.sin(theta) * p.r,
          z = Math.cos(theta) * p.r
        const y = p.y * 0.89 + z * 0.455,
          depth = z * 0.89 - p.y * 0.455
        const alpha = (0.13 + (0.88 * (depth + 1)) / 2) * (state === 'offline' ? 0.45 : 1)
        const size = 0.55 + (depth + 1) * 0.46 + ripples * 0.21
        ctx.fillStyle =
          'hsla(' +
          Math.round(tone + (x + 1) * 30) +
          ', ' +
          (state === 'offline' ? 16 : 95) +
          '%, ' +
          Math.round(light + depth * 10) +
          '%, ' +
          alpha.toFixed(2) +
          ')'
        ctx.fillRect(radius * (0.91 * x - 0.415 * y), radius * (0.415 * x + 0.91 * y), size * 1.42, size * 1.42)
      }
      if (!reduced && !document.hidden) frame = requestAnimationFrame(render)
    }
    const refresh = () => {
      cancelAnimationFrame(frame)
      if (!document.hidden) frame = requestAnimationFrame(render)
    }
    const observer = new MutationObserver(refresh)
    observer.observe(document.documentElement, { attributes: true, attributeFilter: ['class'] })
    document.addEventListener('visibilitychange', refresh)
    refresh()
    return () => {
      observer.disconnect()
      cancelAnimationFrame(frame)
      document.removeEventListener('visibilitychange', refresh)
    }
  }, [reduced, staticPhase])
  return <canvas ref={ref} className="aspect-square w-full max-w-[350px]" aria-hidden />
}
