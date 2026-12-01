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

function moveOuterScroll(top: number, max: number, delta: number) {
  const target = top + delta
  const nextTop = Math.max(0, Math.min(target, max))
  return { top: nextTop, remaining: target - nextTop }
}

export function moveHistory(remaining: number, delta: number, cellHeight: number, viewportY: number, baseY: number) {
  const offset = remaining + delta
  const nextRow = Math.max(0, Math.min(viewportY + Math.trunc(offset / cellHeight), baseY))
  const lines = nextRow - viewportY
  const atBoundary = (offset < 0 && nextRow === 0) || (offset > 0 && nextRow === baseY)
  return { lines, offset: atBoundary ? 0 : offset - lines * cellHeight, atBoundary }
}

type VerticalScroll = {
  outerTop: number; outerMax: number; viewportY: number; baseY: number; cellHeight: number; offset: number
}

export function stepVerticalScroll(scroll: VerticalScroll, delta: number) {
  const { outerTop, outerMax, viewportY, baseY, cellHeight, offset } = scroll
  const direction = Math.sign(delta)
  // 反向时先走完上一段的像素余量，再跨到另一层。
  const pullback = delta * offset < 0 ? direction * Math.min(Math.abs(delta), Math.abs(offset)) : 0
  const travel = delta - pullback
  const outer = direction < 0
    ? moveOuterScroll(outerTop, outerMax, travel)
    : { top: outerTop, remaining: travel }
  const historyOffset = offset + pullback
  const history = moveHistory(historyOffset, outer.remaining, cellHeight, viewportY, baseY)
  const nextRow = viewportY + history.lines
  // 朝当前屏滚动时，先把历史滚回 baseY，再把该帧剩下的像素交给外层。
  const nextTop = direction > 0 && history.atBoundary
    ? moveOuterScroll(outer.top, outerMax, historyOffset + outer.remaining - history.lines * cellHeight).top
    : outer.top
  const atBoundary = history.offset === 0 && (direction < 0
    ? nextTop <= 0 && nextRow === 0
    : direction > 0 && nextTop >= outerMax && nextRow === baseY)
  return {
    outerTop: nextTop, lines: history.lines, offset: history.offset, atBoundary,
    moved: nextTop !== outerTop || history.lines !== 0 || history.offset !== offset,
  }
}
