<script setup lang="ts">
import { computed } from 'vue'
import { harnessIcon, type HarnessIconId } from '../sidebar-layout'
import agentSrc from '../assets/harness-icons/agent.svg'
import ampSrc from '../assets/harness-icons/amp.svg'
import antigravitySrc from '../assets/harness-icons/antigravity.svg'
import claudeSrc from '../assets/harness-icons/claude.svg'
import codexSrc from '../assets/harness-icons/codex.svg'
import copilotSrc from '../assets/harness-icons/copilot.svg'
import crushSrc from '../assets/harness-icons/crush.svg'
import cursorSrc from '../assets/harness-icons/cursor.svg'
import dshTuiSrc from '../assets/harness-icons/dsh-tui.svg'
import geminiSrc from '../assets/harness-icons/gemini.svg'
import gooseSrc from '../assets/harness-icons/goose.svg'
import grokSrc from '../assets/harness-icons/grok.svg'
import kimiSrc from '../assets/harness-icons/kimi.svg'
import kiroSrc from '../assets/harness-icons/kiro.svg'
import ollamaSrc from '../assets/harness-icons/ollama.svg'
import ompSrc from '../assets/harness-icons/omp.svg'
import opencodeSrc from '../assets/harness-icons/opencode.svg'
import piSrc from '../assets/harness-icons/pi.svg'
import programSrc from '../assets/harness-icons/program.svg'
import qoderSrc from '../assets/harness-icons/qoder.svg'
import shellSrc from '../assets/harness-icons/shell.svg'

const ICONS: Record<HarnessIconId, { src: string; tint: boolean; tile?: boolean }> = {
  antigravity: { src: antigravitySrc, tint: false },
  claude: { src: claudeSrc, tint: false },
  codex: { src: codexSrc, tint: false },
  omp: { src: ompSrc, tint: true },
  pi: { src: piSrc, tint: true },
  gemini: { src: geminiSrc, tint: true },
  opencode: { src: opencodeSrc, tint: true },
  cursor: { src: cursorSrc, tint: true },
  copilot: { src: copilotSrc, tint: true },
  amp: { src: ampSrc, tint: false },
  kimi: { src: kimiSrc, tint: false, tile: true },
  kiro: { src: kiroSrc, tint: false },
  goose: { src: gooseSrc, tint: true },
  grok: { src: grokSrc, tint: true },
  'dsh-tui': { src: dshTuiSrc, tint: true },
  crush: { src: crushSrc, tint: false },
  qoder: { src: qoderSrc, tint: true },
  ollama: { src: ollamaSrc, tint: true },
  agent: { src: agentSrc, tint: true },
  shell: { src: shellSrc, tint: true },
  program: { src: programSrc, tint: true },
}

const props = defineProps<{ command?: string; app?: string }>()
const icon = computed(() => harnessIcon(props.command, props.app))
const spec = computed(() => ICONS[icon.value])
const maskUrl = computed(() => `url(${JSON.stringify(spec.value.src)})`)
</script>

<template>
  <span v-if="spec.tint" class="harness-icon harness-icon-tinted" :data-icon="icon"
    :style="{ '--harness-icon': maskUrl }" aria-hidden="true"></span>
  <img v-else :src="spec.src" alt="" class="harness-icon" :class="{ 'harness-icon-tile': spec.tile }"
    :data-icon="icon" aria-hidden="true" draggable="false" />
</template>

<style scoped>
.harness-icon {
  display: block;
  flex: none;
  object-fit: contain;
}
.harness-icon-tile {
  background: #1c1d21;
  border-radius: 3px;
  padding: 1.5px;
  box-sizing: border-box;
}
.harness-icon-tinted {
  background-color: currentColor;
  color: var(--limpet-text);
  mask: var(--harness-icon) center / contain no-repeat;
  forced-color-adjust: none;
}
[data-icon="program"], [data-icon="agent"] { color: var(--limpet-muted); }
[data-icon="shell"] { color: light-dark(#0284c7, #60a5fa); }
[data-icon="gemini"] { color: light-dark(#6d4aff, #a78bfa); }
</style>
