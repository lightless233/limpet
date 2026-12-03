# Spec 024：移动端快捷粘贴、实时框大段自动包裹与快捷栏排布调整

- 日期：2026-12-03
- 状态：草稿（待静态工程审计）
- 关联与范围：
  - **纯前端改动**（`web/src/mobile-input.ts`、`web/src/components/TerminalView.vue`、`web/src/components/AppIcon.vue`、`web/src/style.css` 及对应单测），零后端与 SQLite 变更（`user_version` 保持 `2`）；
  - 完整延续 [Spec 007](007-2026-11-26-web-ui-pwa-and-lock-width.md) 移动端底部快捷键栏与输入条契约、[Spec 013](013-2026-11-30-mobile-text-selection-and-contextmenu.md) 实时输入框 IME/哨兵契约、[Spec 018](018-2026-12-02-lock-width-restore-and-mobile-bracketed-paste.md) 移动端 bracketed paste 契约，以及 [Spec 023](023-2026-12-03-osc52-remote-clipboard.md) 的统一轻反馈位与兜底条优先级；
  - **保留 `tests/limet-reconnect-browser-test.mjs` `S1–S10` 全部回归断言**（特别保留 `S9` 精确按钮名 `Ctrl` 带 `aria-pressed`、`Ctrl+C` 无 `aria-pressed`、`输入条` 切换 `终端输入`/`仅发字`/`发送`），不修改 `tests/limet-reconnect-browser-test.mjs` 与 `deploy/install.sh`；
  - 严禁触碰正式 `~/.limpet` 与既有 `~/.limpet-dev`。

---

## 背景与目标

1. **移动端微信输入法等快捷粘贴不折叠**：在手机端使用微信输入法、搜狗、百度、部分 Android Gboard 的键盘上方剪贴板快捷条往底部「实时输入」框粘贴大段内容时，输入法通过 `commitText` 或组词提交注入文本——不触发 `paste` 事件，上报的 `inputType` 也常非 `insertFromPaste`，导致绕过 Spec 018 的 bracketed paste 裸发进终端，无法折叠为 `[+xxxx chars]` / `[+xxx lines]`，且单行 `<input>` 可能丢失多行换行。
2. **移动端底部快捷栏排布不顺手**：当前最左侧被低频/中断类按键（`Esc`、`Ctrl+C`）占据，上排的 `Enter` 与下排右下角 `↵` 重复占位，且缺少高频的 `Shift+Enter`（输入框换行不提交）与一键粘贴入口。

本 Spec 目标：
1. 在移动端底部快捷栏右侧固定区新增一键**「粘贴」**按钮，直接读取系统剪贴板（100% 保留换行并按 `?2004h` 走 bracketed paste，展开多行输入条时插进草稿框光标处）；
2. 在不替换 `<input type="search">` 结构、不破坏既有 IME/哨兵机制的前提下，为实时输入框补齐**大段/含换行突增文本自动包裹**兜底；
3. 按移动端高频使用习惯重排单行快捷栏（`⇧↵` 置顶首屏、移除上排重复 `Enter`、`Esc` 与方向键右置，保留单行不占用额外纵向高度）。

---

## 一、快捷栏一键「粘贴」按钮

### 1.1 位置、焦点与可用状态
- 位于移动端底部快捷栏（`.terminal-key-row`）**右侧固定区**、`输入条` 按钮左侧（与 `输入条` 共处固定区，免横滑），使用 `@lucide/vue` 粘贴图标（`ClipboardPaste`），具备精确可访问名称 `aria-label="粘贴"` 与 `title="粘贴"`；
- 遵循 `.terminal-keys .control` 触控热区规范（`min-inline-size: 44px; min-block-size: 44px`）；
- `@pointerdown` 在主按钮触发且当前焦点位于 `realtimeInput` 或 `composerInput` 时调用 `preventDefault()`，防止点击按钮误收起手机软键盘或丢失输入焦点；
- 禁用态规则：
  - 收起多行输入条（`composerOpen === false`）时：`粘贴` 需直接写入远程终端，因此在 `status !== 'connected' || !props.active || props.ended || props.authExpired || pasting` 时禁用；
  - 展开多行输入条（`composerOpen === true`）时：`粘贴` 仅写入本地草稿框（遵循 Spec 007 / `S9` 重连期间允许编辑草稿契约），因此在 `!props.active || props.ended || props.authExpired || pasting` 时禁用（`reconnecting` 期间仍可用）。

### 1.2 读取、分流与错误处理契约
- 点击按钮在同步用户手势内发起 `navigator.clipboard?.readText()`：
  1. **无 `navigator.clipboard?.readText`（如非 HTTPS 局域网 HTTP）**：不报错、不发送任何字节，在统一顶部轻反馈位（`.terminal-copy-feedback`）显示「无法读取剪贴板」（约 `1.5s`）。
  2. **读取被拒绝或抛错（如用户拒绝剪贴板权限 `NotAllowedError`、Safari 取消气泡）**：在校验仍为当次有效请求且会话仍活跃后，显示「无法读取剪贴板」（约 `1.5s`），不向终端发送任何字节；用户仍可回退使用长按系统「粘贴」或手贴进多行输入条。
  3. **剪贴板为空（`text === ''`）**：不向终端发送字节、不改草稿，显示「剪贴板为空」（约 `1.2s`）。
  4. **读取成功且非空（`text.length > 0`）**：
     - **当 `composerOpen === false`（直发终端）**：
       - 再次校验会话仍活跃、同一连接且 `status === 'connected'`、未展开多行输入条、且本次请求未被失效；
       - 执行 `prepareRealtimePaste()`（熄灭粘性 `Ctrl`，收敛已结束组词或取消未结束组词）；
       - 复用既有 `pasteEdit(synced, selection, text, term.value?.modes.bracketedPasteMode ?? false)` 经 `finishRealtimePaste` 发送（`\r?\n → \r`，开启 `?2004h` 时自动剥离内部 `\x1b[200~`/`\x1b[201~` 并包裹 `\x1b[200~...\x1b[201~]`），随后重置实时框镜像。
     - **当 `composerOpen === true`（插入多行草稿框）**：
       - 再次校验会话仍活跃、仍处于 `composerOpen === true` 且请求未被失效；
       - 读取此刻 `composerInput` 的当前选区 `(selectionStart, selectionEnd)`（若不可用则回退 `draft.length`），将 `text` 原样插入该选区替换旧选中内容；
       - 在 `nextTick()` 将光标移至 `selectionStart + text.length` 并保持草稿框焦点（`focus({ preventScroll: true })`）。
- **在途防重与失活防串台**：
  - 每次点击递增单调 `pasteSeq` 并在 `readText()` 期间置位 `pasting = true`（`finally` 复位，防止连续双击导致双发）；
  - 在 `deactivate()`、`disposeConnection()`、`finishConnection()`、`toggleComposer()`、组件卸载以及 `props.ended` / `props.authExpired` 变为 `true` 时，立即递增 `pasteSeq` 令所有在途 `readText()` 失效（若此时切回其他会话或状态变化，旧 Promise 返回必须静默丢弃，绝不向错误会话发送或写入旧草稿）。
- **统一顶部轻反馈位**：
  - 将既有 `showCopyFeedback(copied, duration)` 泛化为支持自定义短文案的统一顶部反馈函数（复用 `.terminal-copy-feedback` 展示位与单一 `copyFeedbackTimer` 归属），保持与 Spec 023 `v-if="copyFeedback"` 优先于 `v-else-if="clipboardOffer"` 的既有规则，不误丢待点击的 OSC 52 兜底条目。

---

## 二、实时输入框大段突增自动包裹兜底

### 2.1 触发前提与最小侵入约束
- **保留 `<input type="search">` 结构**：不替换为 `<textarea>`，不改变既有哨兵字符（`\u200b`）、回车提交（`enterkeyhint="send"`）、普通单字/短词同步与拼音实时组词流程；
- **仅在终端开启 bracketed paste（`term.value?.modes.bracketedPasteMode === true`）时生效**：未开启 `?2004h` 时一律保持原有 `syncRealtime` 路径；
- **纯函数突增判定（`web/src/mobile-input.ts`）**：
  - 仅针对**本次净新增文本**判定，绝不按整个输入框累计长度判定（逐字连续输入 40 个字时每次净增 1 字，不得误判）；
  - 判定条件 `isBurstPaste(inserted)`：净新增文本包含换行符（`\n` 或 `\r`），**或** Unicode 码点长度（`Array.from(inserted).length`）**`>= 32`**。

### 2.2 覆盖路径与防双发规则
1. **非组词 `beforeinput` / `input` 路径**（覆盖微信输入法 / 搜狗 / 百度 / Gboard 走 `commitText` 报 `insertText` / `insertReplacementText` / `''` 的快捷粘贴）：
   - 既有 `inputType === 'insertFromPaste'` 与原生 `paste` 事件逻辑保持原样；
   - 在 `realtimeBeforeInput` 中，当 `bracketed && !composition && !event.isComposing` 且 `inputType` 属于 `insertText`、`insertReplacementText` 或 `''` 时：
     - 读取 `data = event.data ?? event.dataTransfer?.getData('text/plain') ?? ''`；
     - 若 `isBurstPaste(data)` 为真：
       - 若 `event.cancelable` 为真：调用 `event.preventDefault()`、熄灭 `ctrlSticky`，直接经 `finishRealtimePaste(pasteEdit(synced, selection, data, true))` 包裹发送并重置实时框（阻止后续 `input`，杜绝双发）；
       - 若 `event.cancelable` 为假：记录当前 `selection` 交由随后的 `realtimeEdit` 处理；
   - 在 `realtimeEdit` 中，当 `bracketed && !composition && !event.isComposing` 且 `type` 属于 `insertText`、`insertReplacementText` 或 `''` 时，若尚未在 `beforeinput` 消费，先提取本次实际新增片段（复用既有基于 `selection` / `event.data` / 前后缀 diff 的定位算法）；若该片段满足 `isBurstPaste` 则熄灭 `ctrlSticky` 并经 `finishRealtimePaste(pasteEdit(..., true))` 包裹发送；否则回落原有 `syncRealtime(input)`。
2. **输入法组词提交（`compositionend` → `flushComposition`）路径**（覆盖部分输入法通过 `setComposingText + finishComposingText` 一次性塞入剪贴板大段文本的场景）：
   - 在 `flushComposition` 即将同步前，若 `bracketed === true`、且本次相对 `synced` 的净新增文本满足 `isBurstPaste`（且无删改回退冲突，例如纯粹在末尾/替换段一次性提交大段文本），则同样熄灭 `ctrlSticky` 并经 `finishRealtimePaste(pasteEdit(..., true))` 包裹发送并重置实时框；普通短句拼音上屏（`< 32` 码点且无换行）完全走原有 `syncRealtime`。
- **已知平台边界（如实记录）**：在单行 `<input type="search">` 上，若部分手机浏览器在派发 `beforeinput` 之前已自行剥离多行文本里的 `\n`，本兜底仍会将整段文本包进 `\x1b[200~...\x1b[201~]`（触发 `[+xxxx chars]` 折叠而非裸灌），但已被浏览器剥离的换行无法恢复；需要 100% 保留多行换行时使用 §1 的一键「粘贴」按钮或展开多行输入条。

---

## 三、移动端底部快捷栏按键排布调整（版本 1）

保持单行横向滚动 + 右侧固定区结构（不新增双行展开态，不额外挤占软键盘弹起后的纵向终端高度）：

### 3.1 按钮布局与精确语义
- **左侧横向滚动区（`aria-label="终端快捷键"`），严格按以下顺序排列（共 9 键）**：
  1. **`⇧↵`**：`aria-label="Shift+Enter"`，`title="换行（Shift+Enter）"`，点击发送 CSI u 序列 `\x1b[13;2u`（先按 `syncTail = true` 同步实时框尾部未提交字符再发送；移动端发送后**不** `blur()` 收起键盘，便于换行后继续输入）；
  2. **`Tab`**：发送 `\t`；
  3. **`Ctrl+C`**：保持精确按钮名 `Ctrl+C`、无 `aria-pressed`（满足 `S9` 断言），发送 `\x03`；
  4. **`Ctrl`**：保持精确按钮名 `Ctrl`、带 `:aria-pressed="ctrlSticky"` 粘性修饰态（满足 `S9` 断言），点击切换点亮/熄灭并在收起多行输入条时聚焦实时框；
  5. **`↑`**：发送 `\x1b[A`；
  6. **`↓`**：发送 `\x1b[B`；
  7. **`←`**：发送 `\x1b[D`；
  8. **`→`**：发送 `\x1b[C`；
  9. **`Esc`**：发送 `\x1b`。
- **移除上排冗余的 `Enter` 按钮**（下排默认输入行右侧保留 `发送回车` `↵` 按钮；展开多行输入条时保留 `仅发字` 与 `发送` 按钮）。
- **右侧固定区（带左分隔线 `border-l`，免横滑，共 2 键）**：
  1. **`粘贴`**（新增，`aria-label="粘贴"`，`title="粘贴"`，`ClipboardPaste` 图标）；
  2. **`输入条`**（保留精确名称 `aria-label="输入条"`、`title="输入条"`、`:aria-expanded="composerOpen"`，满足 `S9` 断言）。
- **下排默认实时输入行**：保持 `[ 实时输入 ]` + `[ 发送回车 ↵ ]` 不变。

### 3.2 窄屏像素预算与兼容边界
- 在 `360×800` 与 `375×812` 移动视口下：
  - 右侧固定区 2 个 `44×44px` 按钮固定可见、不换行；
  - 左侧滚动区首屏无需横滑即可直接触达 `⇧↵`、`Tab`、`Ctrl+C`、`Ctrl` 四个高频键，其余 5 键（`↑ ↓ ← → Esc`）可流畅横滑到达；
  - 整页无横向溢出（`document.documentElement.scrollWidth <= document.documentElement.clientWidth`），快捷栏行高保持单行紧凑不折行；
- 桌面细指针（`min-width: 768px` 且 `pointer: fine`）继续按既有 CSS 隐藏 `.terminal-keys`。

---

## 四、非目标

- 不将实时输入框从 `<input type="search">` 改造为 `<textarea>`；
- 不新增粘性 `Shift` 或 `Shift+Tab` 按钮；
- 不新增可折叠双行快捷栏抽屉；
- 不修改后端 Go 代码、SQLite schema、`deploy/install.sh` 或既有 `tests/limet-reconnect-browser-test.mjs`。

---

## 五、验收标准

1. **前端单测（`npm --prefix web test`）**：
   - `isBurstPaste` 边界：31 码点单行（`false`）、32 码点单行含多字节中文/Emoji（`true`）、短文本含 `\n` 或 `\r`（`true`）、空串（`false`）；
   - `burstPasteAfterInput` / 组词突增判定：逐字累加超过 32 字不误判、中段突增 32+ 码点正确输出 `pasteEdit(..., true)`、`bracketed=false` 返回回退普通同步、含 `\x1b[200~` 内部转义剥离；
   - `pnpm --dir web build` 编译通过。
2. **隔离环境 Playwright 专项与双主题移动实拍**：
   - **一键「粘贴」按钮**：
     - 收起多行输入条且 `?2004h` 开启时，点击「粘贴」读取含多行中文与换行的剪贴板内容，断言 PTY 收到完整 `\x1b[200~...\x1b[201~]`（保留换行）且熄灭粘性 `Ctrl`；
     - 展开多行输入条时，点击「粘贴」将剪贴板插入草稿框指定光标位置并保留光标与焦点（且在 `reconnecting` 期间依然可用）；
     - 剪贴板为空显示「剪贴板为空」且 PTY 0 字节；权限拒绝或删除 `navigator.clipboard.readText` 显示「无法读取剪贴板」且 PTY 0 字节；
     - 在途异步 `readText()` 期间切换会话 / 切开多行输入条 / 触发 `authExpired` 后返回，断言旧读取被丢弃、0 串台发送；在途期间连点按钮不触发双发。
   - **实时框大段突增兜底**：
     - `?2004h` 开启时，模拟微信输入法非 `insertFromPaste`（`inputType: 'insertText'` 可取消 `beforeinput`、不可取消 `beforeinput` + `input`、以及 `compositionend` 一次性提交）塞入 `>= 32` 码点或含 `\n` 文本，断言 PTY 收到单份 `\x1b[200~...\x1b[201~]` 且无双发；
     - 模拟普通打字（`/`、`/copy`、逐字连续敲 40 个字符、15 字拼音组词上屏），断言均走普通实时字节流、绝不包裹 `\x1b[200~`。
   - **快捷栏排布与 `⇧↵` 验证**：
     - 断言左侧滚动区按钮顺序严格为 `⇧↵`、`Tab`、`Ctrl+C`、`Ctrl`、`↑`、`↓`、`←`、`→`、`Esc`（上排无 `Enter`），右侧固定区为 `粘贴`、`输入条`；
     - 点击 `⇧↵` 断言 PTY 收到 `\x1b[13;2u]` 且移动端实时输入框焦点不被 `blur()` 收起；
     - 深/浅双主题 × `360×800` 与 `375×812` 移动视口实拍截图（含默认态、多行输入条展开态、轻提示态），量测验证首屏 `⇧↵`、`Tab`、`Ctrl+C`、`Ctrl`、`粘贴`、`输入条` 全部在可视视口内、快捷栏单行无换行且整页零横向溢出。
3. **既有回归**：
   - 原样运行 `tests/limet-reconnect-browser-test.mjs` 验证 `S1–S10`（含 `S9` 移动视口全断言）全部通过。
