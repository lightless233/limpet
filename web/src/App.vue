<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, useTemplateRef, watch } from 'vue'
import { tabAttention } from './attention'
import AppIcon from './components/AppIcon.vue'
import SessionList from './components/SessionList.vue'
import TerminalView from './components/TerminalView.vue'
import { useSessions } from './sessions'

const store = useSessions()
const list = useTemplateRef('list')
const activeId = ref<string>()
const initialName = ref('')
const activeName = computed(() => store.sessions.value.find((s) => s.id === activeId.value)?.name ?? initialName.value)
let stopAutoRefresh: (() => void) | undefined
const renderAttention = tabAttention(document)
watch(() => store.unread.value.size, renderAttention, { immediate: true })
watch(activeId, store.syncFocus, { flush: 'sync' })

function open(id: string, name: string) {
  const entering = !activeId.value
  const switching = activeId.value !== undefined && activeId.value !== id
  activeId.value = id
  store.markSeen(id)
  initialName.value = name
  // PWA/浏览器的返回手势依赖历史栈：进终端压一条记录；终端间切换原地替换，
  // 保证无论切过几个会话，一次返回都直接回到会话列表。不改 URL 路径。
  if (entering) history.pushState({ limpetSession: id, limpetName: name }, '')
  else if (switching) history.replaceState({ limpetSession: id, limpetName: name }, '')
}

function back() {
  // 有本页压入的历史记录时交给 popstate 回列表（弹掉该记录，避免残留前进项）。
  if (history.state?.limpetSession) {
    history.back()
    return
  }
  activeId.value = undefined
  void store.refresh({ silent: true })
}

function onPopState(e: PopStateEvent) {
  const state = e.state as { limpetSession?: string; limpetName?: string } | null
  if (state?.limpetSession) {
    activeId.value = state.limpetSession
    initialName.value = state.limpetName ?? ''
    return
  }
  activeId.value = undefined
  void store.refresh({ silent: true })
}

onMounted(() => {
  // 刷新/重载后历史条目可能残留上一轮的会话标记：清掉，让返回手势仍等价于回列表。
  if (history.state?.limpetSession) history.replaceState(null, '')
  window.addEventListener('popstate', onPopState)
  void store.refresh({ silent: true })
  void store.loadScrollback()
  stopAutoRefresh = store.startAutoRefresh(() => activeId.value)
})

onBeforeUnmount(() => {
  window.removeEventListener('popstate', onPopState)
  stopAutoRefresh?.()
  renderAttention(0)
})
</script>

<template>
  <div class="grid h-dvh min-w-0 grid-cols-[minmax(0,1fr)] lg:grid-cols-[18rem_minmax(0,1fr)]">
    <SessionList
      ref="list"
      :class="activeId ? 'hidden lg:flex' : 'flex'"
      :store="store"
      :active-id="activeId"
      @open="open"
    />
    <TerminalView
      v-if="activeId"
      :key="activeId"
      :session-id="activeId"
      :session-name="activeName"
      :active-harness="store.harnessFor(activeId)"
      :sessions="store.sessions.value"
      :unread="store.unread.value"
      :sessions-loading="store.loading.value"
      :sessions-refreshing="store.refreshing.value"
      :sessions-error="store.loadError.value"
      :auth-expired="store.authExpired.value"
      :scrollback="store.scrollback.value"
      :order="store.order.value"
      :load-scrollback="store.loadScrollback"
      :save-scrollback="store.saveScrollback"
      @refresh-sessions="store.refresh"
      @session-auth-expired="store.authExpired.value = true"
      @open-session="open"
      @back="back"
    />
    <main v-else class="hidden min-h-0 min-w-0 place-items-center lg:grid">
      <div class="grid justify-items-center gap-4 text-sm text-[var(--limpet-muted)]">
        <AppIcon name="terminal" />
        <p>选择会话以打开终端</p>
        <button v-if="!store.authExpired.value" class="control" @click="list?.openCreate()">
          <AppIcon name="add" /> 新建会话
        </button>
      </div>
    </main>
  </div>
</template>
