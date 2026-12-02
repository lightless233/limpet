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
import AppIcon from './AppIcon.vue'

defineProps<{ status: HarnessStatus; newCompletion?: number; compact?: boolean }>()
</script>

<template>
  <span class="session-status-label inline-flex shrink-0 items-center gap-1 whitespace-nowrap text-[length:var(--limpet-size-ui)] font-medium tabular-nums"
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
