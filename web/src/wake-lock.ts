import { ref } from 'vue'

const STORAGE_KEY = 'limpet.wakeLock'
const capture = { capture: true }

export function createWakeLock(env: Pick<Window, 'document' | 'navigator' | 'matchMedia' | 'localStorage'>) {
  const { document, navigator } = env
  const wakeLockSupported = typeof navigator.wakeLock?.request === 'function'
  const wakeLockEnabled = ref(false)
  let held: WakeLockSentinel | undefined
  let pending = false
  let firstAutomatic = true

  function readPreference() {
    try {
      const value = env.localStorage.getItem(STORAGE_KEY)
      if (value === 'true' || value === 'false') return value === 'true'
    } catch { /* 按当前运行模式取默认值。 */ }
    return env.matchMedia('(display-mode: standalone)').matches ||
      ('standalone' in navigator && navigator.standalone === true)
  }

  function clearRetry() {
    document.removeEventListener('pointerup', retry, capture)
    document.removeEventListener('keydown', retry, capture)
  }

  function retry() {
    clearRetry()
    void sync(false)
  }

  const wanted = () => wakeLockEnabled.value && document.visibilityState === 'visible'

  async function sync(automatic: boolean) {
    if (!wanted()) {
      void held?.release()
      held = undefined
      return
    }
    if (!wakeLockSupported || pending || held) return

    const retryOnDenial = automatic && firstAutomatic
    if (automatic) firstAutomatic = false
    pending = true
    let lock: WakeLockSentinel
    try {
      lock = await navigator.wakeLock.request('screen')
    } catch {
      // WebKit 首次自动申请可能需要用户手势，仅补偿一次。
      if (retryOnDenial && wakeLockEnabled.value) {
        document.addEventListener('pointerup', retry, capture)
        document.addEventListener('keydown', retry, capture)
      }
      return
    } finally {
      pending = false
    }

    clearRetry()
    if (!wanted()) {
      void lock.release()
      return
    }
    held = lock
    lock.addEventListener('release', () => {
      if (held === lock) held = undefined
    }, { once: true })
  }

  function setWakeLockEnabled(enabled: boolean) {
    if (enabled === wakeLockEnabled.value) {
      if (enabled) void sync(false)
      return
    }
    wakeLockEnabled.value = enabled
    if (!enabled) clearRetry()
    try {
      env.localStorage.setItem(STORAGE_KEY, String(enabled))
    } catch { /* 当前页面仍生效，仅不持久化。 */ }
    void sync(false)
  }

  function initWakeLock() {
    wakeLockEnabled.value = readPreference()
    if (!wakeLockSupported) return
    document.addEventListener('visibilitychange', () => void sync(true))
    void sync(true)
  }

  return { initWakeLock, setWakeLockEnabled, wakeLockEnabled, wakeLockSupported }
}

export const { initWakeLock, setWakeLockEnabled, wakeLockEnabled, wakeLockSupported } = createWakeLock(globalThis)
