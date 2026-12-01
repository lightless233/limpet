const SAMPLE_WINDOW_MS = 100
const RELEASE_SPEED = 0.12
const STOP_SPEED = 0.025
const DAMPING = 0.008

export type MotionSample = { time: number; position: number }

export function sampleMotion(samples: MotionSample[], time: number, delta: number) {
  const position = (samples.at(-1)?.position ?? 0) + delta
  // 保留窗口前的最后一个采样，供窗口起点插值。
  while (samples.length > 1 && samples[1]!.time <= time - SAMPLE_WINDOW_MS) samples.shift()
  samples.push({ time, position })
}

export function releaseVelocity(samples: MotionSample[], time: number) {
  const last = samples.at(-1)
  if (!last || time - last.time >= SAMPLE_WINDOW_MS) return 0
  const startTime = Math.max(samples[0]!.time, time - SAMPLE_WINDOW_MS)
  const next = samples.findIndex((sample) => sample.time > startTime)
  if (next <= 0) return 0
  const before = samples[next - 1]!
  const after = samples[next]!
  const start = before.position + (after.position - before.position) *
    (startTime - before.time) / (after.time - before.time)
  const speed = (last.position - start) / (time - startTime)
  return Math.abs(speed) >= RELEASE_SPEED ? speed : 0
}

export function decayVelocity(speed: number, elapsed: number) {
  const next = speed * Math.exp(-DAMPING * Math.min(32, elapsed))
  return { delta: (speed - next) / DAMPING, speed: Math.abs(next) >= STOP_SPEED ? next : 0 }
}

export function moveOuterScroll(top: number, max: number, delta: number) {
  const nextTop = Math.max(0, Math.min(top + delta, max))
  return { top: nextTop, remaining: delta - (nextTop - top) }
}

export function moveHistory(remaining: number, delta: number, cellHeight: number, viewportY: number, baseY: number) {
  const offset = remaining + delta
  const nextRow = Math.max(0, Math.min(viewportY + Math.trunc(offset / cellHeight), baseY))
  const lines = nextRow - viewportY
  const atBoundary = (offset < 0 && nextRow === 0) || (offset > 0 && nextRow === baseY)
  return { lines, offset: atBoundary ? 0 : offset - lines * cellHeight, atBoundary }
}
