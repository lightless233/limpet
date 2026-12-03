<script setup lang="ts">
import {
  ArrowDownToLine, ArrowLeft, Check, ChevronDown, ChevronRight, CircleAlert,
  ClipboardPaste, Copy, CornerDownLeft, Ellipsis, Folder, FolderOpen, FolderPlus, GripVertical,
  Info, LoaderCircle, Lock, LockOpen, MessageSquareText, Minus, Moon,
  PanelLeftClose, PanelLeftOpen, Pencil, Plus, RefreshCw, Sun, Terminal, X,
} from '@lucide/vue'

const icons = {
  add: Plus,
  edit: Pencil,
  copy: Copy,
  paste: ClipboardPaste,
  info: Info,
  close: X,
  terminal: Terminal,
  back: ArrowLeft,
  down: ChevronDown,
  right: ChevronRight,
  lock: Lock,
  lockOpen: LockOpen,
  more: Ellipsis,
  minus: Minus,
  bottom: ArrowDownToLine,
  composer: MessageSquareText,
  enter: CornerDownLeft,
  refresh: RefreshCw,
  activity: LoaderCircle,
  check: Check,
  alert: CircleAlert,
  folder: Folder,
  folderOpen: FolderOpen,
  folderPlus: FolderPlus,
  sun: Sun,
  moon: Moon,
  grip: GripVertical,
  panelClose: PanelLeftClose,
  panelOpen: PanelLeftOpen,
}

withDefaults(defineProps<{ name: keyof typeof icons; size?: number }>(), { size: 16 })
</script>

<template>
  <component :is="icons[name]" :size="size" :stroke-width="1.75" aria-hidden="true" />
</template>
