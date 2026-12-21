<script lang="ts">
import type { HarnessStatus } from '../attention'
const blockedLabels = { permission: '待审批', question: '待回复', auth: '待登录' }
export function statusLabel(status: HarnessStatus) {
  switch (status.state) {
    case 'working': return status.progress === undefined ? '工作中' : `工作中 ${status.progress}%`
    case 'done': return '已完成'
    case 'blocked': return status.kind ? blockedLabels[status.kind] : '待确认'
    case 'error': return '出错'
    default: return ''
  }
}
</script>

<script setup lang="ts">
import { computed } from 'vue'
import { visibleStatus } from '../attention'
import AppIcon from './AppIcon.vue'

const props = defineProps<{
  status?: HarnessStatus | null
  newCompletion?: number
  compact?: boolean
  ring?: boolean
  unread?: boolean
  attached?: boolean
}>()
const state = computed(() => visibleStatus(props.status, !!props.unread || !!props.newCompletion)
  ?? (!props.status && props.attached ? 'attached' : 'idle'))
const label = computed(() => state.value === 'attached' ? '使用中'
  : state.value === 'idle' ? '空闲' : statusLabel(props.status!))
</script>

<template>
  <span v-if="ring" class="status-ring" role="img" :data-session-status="state"
    :aria-label="label" :title="status?.message || label">
    <svg v-if="state === 'working'" class="activity-spinner" viewBox="0 0 16 16" aria-hidden="true">
      <circle cx="8" cy="8" r="5.3" fill="none" stroke="var(--limpet-ring-track)" stroke-width="1.75"/>
      <path d="M8 2.7a5.3 5.3 0 1 1-4.6 7.9" fill="none" stroke="var(--limpet-warn)" stroke-width="1.75" stroke-linecap="round"/>
    </svg>
    <svg v-else-if="state === 'error'" viewBox="0 0 16 16" aria-hidden="true">
      <circle cx="8" cy="8" r="5.5" fill="none" stroke="var(--limpet-danger)" stroke-width="1.6"/>
      <path d="M8 5.2v3.2" stroke="var(--limpet-danger)" stroke-width="1.6" stroke-linecap="round"/>
      <circle cx="8" cy="10.7" r="0.9" fill="var(--limpet-danger)"/>
    </svg>
    <span v-else-if="state === 'done'" :key="newCompletion" class="dot-unread" :class="{ 'new-check': newCompletion }"></span>
    <span v-else-if="state === 'blocked'" class="blocked-dot"></span>
    <span v-else :class="state === 'attached' ? 'ring-attached' : 'ring-idle'"></span>
  </span>
  <span v-else-if="status" class="session-status-label inline-flex shrink-0 items-center gap-1 whitespace-nowrap text-[length:var(--limpet-size-ui)] font-medium tabular-nums"
    :data-session-status="status.state" :title="status.message || undefined">
    <template v-if="!compact">
      <AppIcon v-if="status.state === 'working'" name="activity" class="activity-spinner size-3.5 shrink-0" />
      <span v-else-if="status.state === 'blocked'" class="blocked-dot size-1.5 shrink-0 rounded-full bg-current" aria-hidden="true"></span>
      <AppIcon v-else-if="status.state === 'done'" :key="newCompletion" name="check" class="size-3.5 shrink-0"
        :class="{ 'new-check': newCompletion }" />
      <AppIcon v-else-if="status.state === 'error'" name="alert" class="size-3.5 shrink-0" />
    </template>
    <span class="session-status-text">{{ statusLabel(status) }}</span>
  </span>
</template>

<style scoped>
.status-ring { width: 15px; height: 15px; flex: none; display: inline-grid; place-items: center; }
.status-ring svg { width: 100%; height: 100%; }
.ring-idle { width: 9px; height: 9px; border-radius: 50%; border: 1.5px solid var(--limpet-ring-idle); }
.ring-attached {
  width: 9px; height: 9px; border-radius: 50%;
  border: 1.5px solid var(--limpet-muted);
  background: radial-gradient(circle, var(--limpet-muted) 0 2px, transparent 2.5px);
}
.dot-unread {
  width: 8px; height: 8px; border-radius: 50%;
  background: var(--limpet-accent);
  box-shadow: 0 0 0 2.5px color-mix(in srgb, var(--limpet-accent) 22%, transparent);
}
.status-ring .blocked-dot {
  width: 8px; height: 8px; border-radius: 50%;
  background: var(--limpet-warn);
  box-shadow: 0 0 0 3px color-mix(in srgb, var(--limpet-warn) 24%, transparent);
}

.session-status-label { color: var(--limpet-status-color); }

@media (prefers-reduced-motion: no-preference) {
  .activity-spinner { animation: status-spin 900ms linear infinite; }
  .blocked-dot { animation: blocked-pulse 2s ease-in-out infinite; }
  .new-check { animation: done-check 650ms ease-out both; }
}
@keyframes status-spin { to { rotate: 1turn; } }
@keyframes blocked-pulse { 50% { opacity: 0.6; scale: 1.35; } }
@keyframes done-check {
  0% { opacity: 0.35; scale: 0.55; }
  45% { scale: 1.35; }
  75% { scale: 0.9; }
  100% { opacity: 1; scale: 1; }
}
</style>
