<script setup lang="ts">
import {
  ArrowDownToLine, ArrowLeft, Check, ChevronDown, ChevronRight, ChevronsDownUp, ChevronsUpDown, CircleAlert,
  ClipboardPaste, Copy, CornerDownLeft, Ellipsis, FileText, Folder, FolderOpen, FolderPlus, GitBranch, GripVertical,
  Image, Info, Keyboard, LoaderCircle, Maximize2, Minus, Moon, MoveHorizontal,
  PanelLeftClose, PanelLeftOpen, Pencil, Plus, RefreshCw, SendHorizontal, Sun, Terminal, X,
} from '@lucide/vue'

const icons = {
  add: Plus,
  collapseAll: ChevronsDownUp,
  expandAll: ChevronsUpDown,
  edit: Pencil,
  copy: Copy,
  paste: ClipboardPaste,
  image: Image,
  info: Info,
  close: X,
  terminal: Terminal,
  back: ArrowLeft,
  down: ChevronDown,
  right: ChevronRight,
  fullWidth: MoveHorizontal,
  more: Ellipsis,
  minus: Minus,
  bottom: ArrowDownToLine,
  keyboard: Keyboard,
  expand: Maximize2,
  send: SendHorizontal,
  enter: CornerDownLeft,
  refresh: RefreshCw,
  activity: LoaderCircle,
  check: Check,
  alert: CircleAlert,
  folder: Folder,
  folderOpen: FolderOpen,
  folderPlus: FolderPlus,
  file: FileText,
  branch: GitBranch,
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
