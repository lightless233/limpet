export const TERMINAL_POOL_CAPACITY = 6
export const TERMINAL_LIVENESS_TIMEOUT_MS = 60_000
export const WEBGL_RECOVERY_DELAYS_MS = [500, 1500, 4000] as const
export const WEBGL_STABLE_WINDOW_MS = 10_000

export class WebglRecovery {
  private attempts = 0
  pending = false
  stopped = false

  get hasAttempts() { return this.attempts > 0 }

  onLoss(): number | null {
    this.stopped = this.attempts >= WEBGL_RECOVERY_DELAYS_MS.length
    this.pending = !this.stopped
    return this.nextDelay()
  }

  nextDelay(): number | null {
    return this.pending && !this.stopped ? WEBGL_RECOVERY_DELAYS_MS[this.attempts] ?? null : null
  }

  consumeAttempt() { this.attempts++ }
  onAttached() { this.pending = false }
  onFailedAttempt() { return this.onLoss() }
  onStable() { this.attempts = 0 }
  cancel() { this.pending = false }
}

type TerminalSlot = {
  readonly id: string
  initialName: string
  ended: boolean
}

export class TerminalPool {
  readonly mounted: TerminalSlot[] = []
  private readonly recent: string[] = []

  activate(id: string, name?: string) {
    const slot = this.mounted.find((entry) => entry.id === id)
    if (slot) {
      if (name !== undefined) slot.initialName = name
      this.recent.splice(this.recent.indexOf(id), 1)
    } else {
      if (this.mounted.length === TERMINAL_POOL_CAPACITY) {
        this.remove(this.recent[this.recent.length - 1]!)
      }
      this.mounted.push({ id, initialName: name ?? '', ended: false })
    }
    this.recent.unshift(id)
  }

  remove(id: string) {
    const index = this.mounted.findIndex((slot) => slot.id === id)
    if (index === -1) return
    this.mounted.splice(index, 1)
    this.recent.splice(this.recent.indexOf(id), 1)
  }

  end(id: string, activeId: string | undefined) {
    if (id !== activeId) {
      this.remove(id)
      return
    }
    const slot = this.mounted.find((entry) => entry.id === id)
    if (slot) slot.ended = true
  }

  leave(id: string) {
    if (this.mounted.some((slot) => slot.id === id && slot.ended)) this.remove(id)
  }

  retainActive(activeId: string | undefined) {
    for (const { id } of [...this.mounted]) {
      if (id !== activeId) this.remove(id)
    }
  }
}

export type TerminalStatus = 'connecting' | 'reconnecting' | 'connected' | 'ended' | 'authExpired' | 'error'

type Dial = {
  startedAt: number
  lastMsgAt: number
  ready: boolean
}

export function isConnectionTimedOut(status: TerminalStatus, dial: Dial | undefined, now: number) {
  if (!dial || status === 'ended' || status === 'authExpired' || status === 'error') return false
  const since = dial.ready ? dial.lastMsgAt : dial.startedAt
  return (!dial.ready || status === 'connected') && now - since > TERMINAL_LIVENESS_TIMEOUT_MS
}
