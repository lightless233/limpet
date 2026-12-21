<script setup lang="ts">
import { computed, useId } from 'vue'
import { harnessIcon } from '../sidebar-layout'

const props = defineProps<{ command?: string }>()
const icon = computed(() => harnessIcon(props.command))
const gradient = useId()
</script>

<template>
  <svg class="harness-icon" :data-icon="icon" viewBox="0 0 16 16" aria-hidden="true">
    <template v-if="icon === 'agy'">
      <linearGradient :id="gradient" x1="2" y1="13.5" x2="14" y2="2.5" gradientUnits="userSpaceOnUse">
        <stop offset="0%" stop-color="#3b82f6"/>
        <stop offset="42%" stop-color="#38bdf8"/>
        <stop offset="76%" stop-color="#34d399"/>
        <stop offset="100%" stop-color="#f59e0b"/>
      </linearGradient>
      <path d="M2.2 13.1c2.1-3.3 3.9-10.3 5.8-10.3 1.9 0 3.7 7 5.8 10.3.35.55-.18 1.05-.75.72-1.7-1-3.3-2.55-5.05-2.55s-3.35 1.55-5.05 2.55c-.57.33-1.1-.17-.75-.72Z" :fill="`url(#${gradient})`"/>
    </template>
    <template v-else-if="icon === 'pi'">
      <path d="M3 4.2h10v1.7h-1.8v6.2h-1.8V5.9H6.8v4.3c0 1.4-.4 2.2-1.4 2.7l-.9-1.3c.5-.3.7-.8.7-1.5V5.9H3V4.2Z" fill="currentColor"/>
    </template>
    <template v-else-if="icon === 'codex'">
      <g fill="none" stroke="currentColor" stroke-width="1.45" stroke-linecap="round" stroke-linejoin="round">
        <path d="M8 2.1 13 5v6l-5 2.9L3 11V5l5-2.9Z"/>
        <path d="M8 5.4v5.2M5.7 6.7l4.6 2.6M10.3 6.7 5.7 9.3"/>
      </g>
    </template>
    <template v-else-if="icon === 'claude'">
      <path d="M8 1.6v12.8M2.5 4.8l11 6.4M13.5 4.8l-11 6.4M5 2.3l6 11.4M11 2.3 5 13.7" stroke="#e07b53" stroke-width="1.55" stroke-linecap="round"/>
    </template>
    <template v-else-if="icon === 'shell'">
      <path d="M3 4.8 6.8 8 3 11.2M8.2 11.2h4.8" fill="none" stroke="currentColor" stroke-width="1.65" stroke-linecap="round" stroke-linejoin="round"/>
    </template>
    <template v-else>
      <rect x="2" y="3" width="12" height="10" rx="2" fill="none" stroke="currentColor" stroke-width="1.4"/>
      <path d="M4.8 6.5 7 8.2 4.8 9.9M8.3 9.9h2.8" fill="none" stroke="currentColor" stroke-width="1.35" stroke-linecap="round" stroke-linejoin="round"/>
    </template>
  </svg>
</template>

<style scoped>
.harness-icon { flex: none; color: var(--limpet-text); }
[data-icon="term"] { color: var(--limpet-muted); }
[data-icon="shell"] { color: light-dark(#0284c7, #60a5fa); }
[data-icon="codex"] { color: light-dark(#7c3aed, #a78bfa); }
</style>
