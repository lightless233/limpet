# Spec 024：移动端快捷粘贴、实时框大段自动包裹与快捷栏排布调整

- 日期：2026-12-03
- 状态：已实施并上线验收通过（`29b7a9f`）
- 关联与范围：
  - **纯前端改动**（`web/src/mobile-input.ts`、`web/src/components/TerminalView.vue`、`web/src/components/AppIcon.vue`、`web/src/style.css` 及对应单测），零后端与 SQLite 变更（`user_version` 保持 `2`）；
  - 完整延续 [Spec 007](007-2026-11-26-web-ui-pwa-and-lock-width.md) 移动端底部快捷键栏与输入条契约、[Spec 013](013-2026-11-30-mobile-text-selection-and-contextmenu.md) 实时输入框 IME/哨兵契约、[Spec 018](018-2026-12-02-lock-width-restore-and-mobile-bracketed-paste.md) 移动端 bracketed paste 契约（含混合预编辑与原生粘贴丢弃规则），以及 [Spec 023](023-2026-12-03-osc52-remote-clipboard.md) 的统一轻反馈位与兜底条优先级；
  - **保留 `tests/limet-reconnect-browser-test.mjs` `S1–S10` 全部回归断言**（特别保留 `S9` 精确按钮名 `Ctrl` 带 `aria-pressed`、`Ctrl+C` 无 `aria-pressed`、`输入条` 切换 `终端输入`/`仅发字`/`发送` 及草稿框物理 `Shift+Enter` 插入本地换行），不修改 `tests/limet-reconnect-browser-test.mjs` 与 `deploy/install.sh`；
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
- **可用性与本地终态检查**（`checkSession` 可在父级 `props` 更新前先让本地 `status` 进入 `ended`/`authExpired`，因此始终同时校验 `props` 与本地 `status`）：
  - 收起多行输入条（`composerOpen === false`）时：`粘贴` 需直发远程终端，在 `status !== 'connected' || !props.active || props.ended || props.authExpired || activePasteId !== 0` 时禁用；
  - 展开多行输入条（`composerOpen === true`）时：`粘贴` 仅写入本地草稿框（普通重连 `reconnecting` 期间允许继续编辑与粘贴草稿），在 `!props.active || props.ended || props.authExpired || status === 'ended' || status === 'authExpired' || status === 'error' || activePasteId !== 0` 时禁用。

### 1.2 读取、IME 保护、独占忙态与分流契约
- **未结束组词保护**：
  - 点击「粘贴」时，若当前目标输入框存在**未结束的 IME 组词**（收起输入条时 `composition && !composition.ended`；展开输入条时草稿框处于 `compositionstart` 之后、`compositionend` 之前），**直接返回并保留用户当前预编辑文本**，不读取剪贴板也不破坏预编辑，待用户完成组词后再点；
  - 收起输入条时，若存在**已结束但尚未 flush 的组词**（`composition?.ended`），须先调用 `flushComposition` 完成提交后再继续读取（若 flush 失败则中止本次粘贴）。
- **单请求独占忙态与失效归属**：
  - 使用单调请求号 `pasteSeq` 与当前独占占位 `activePasteId`（初始 `0`）：发起 `readText()` 时分配 `id = ++pasteSeq` 并置 `activePasteId = id`；
  - **失效时立即释放**：发生失活/失效事件时递增 `pasteSeq` 并将 `activePasteId = 0`，避免滞留的旧权限弹窗阻塞新模式或新会话的粘贴；
  - **`finally` 仅释放自身占用**：`if (activePasteId === id) activePasteId = 0`，防止旧请求的 `finally` 误解开后发请求的忙态；
  - **按模式区分失效范围**：
    - `deactivate()`、`disposeConnection()`（仅当当前请求为直发模式，或处于非草稿可继续状态）、`toggleComposer()`、组件卸载、以及 `props.ended`/`props.authExpired` 或本地 `status` 进入 `ended`/`authExpired`/`error` 时，令在途请求失效；
    - 直发模式额外绑定发起时的原连接实例与代际（断线重连即失效，绝不发给新连接）；草稿模式绑定原会话、`props.active`、非终态与 `composerOpen === true`（普通重连换 WS 后仍可继续写入草稿）。
- **读取结果处理（成功、空值、拒绝与 `nextTick` 回调均须复核请求归属 `id === pasteSeq` 及对应模式有效性）**：
  1. **无 `navigator.clipboard?.readText`（如非 HTTPS 局域网 HTTP）**：不报错、不发送字节，在统一顶部轻反馈位（`.terminal-copy-feedback`）显示「无法读取剪贴板」（约 `1.5s`）。
  2. **读取被拒绝或抛错（如 `NotAllowedError`、Safari 取消气泡）**：复核归属有效后显示「无法读取剪贴板」（约 `1.5s`），不发送字节。
  3. **剪贴板为空（`text === ''`）**：复核归属有效后显示「剪贴板为空」（约 `1.2s`），不发送字节、不改草稿。
  4. **读取成功且非空（`text.length > 0`）**：
     - **直发模式（`composerOpen === false`）**：复核归属、原连接、`status === 'connected'`、无未结束组词（若期间产生了已结束组词先 flush，产生未结束组词则安全放弃）后，熄灭粘性 `Ctrl`（`ctrlSticky = false`），按当前去哨兵后的有效选区调用 `pasteEdit(synced, selection, text, term.value?.modes.bracketedPasteMode ?? false)`（`\r?\n → \r`，开启 `?2004h` 时剥离内部 `\x1b[200~`/`\x1b[201~` 并包裹为 `\x1b[200~...\x1b[201~`）经 `finishRealtimePaste` 发送并重置实时框镜像；
     - **草稿模式（`composerOpen === true`）**：复核归属、非终态且草稿框无未结束组词后，先将 `text` 中的 `\r\n` 和 `\r` 归一为 `\n`（与 `<textarea>` DOM 换行语义一致），读取此刻 `composerInput` 的当前选区 `(selectionStart, selectionEnd)`（不可用时回退 `draft.length`）插入归一化文本；在 `nextTick()` 中再次复核归属与草稿模式有效后，按归一化文本的 UTF-16 长度设置光标至 `selectionStart + normalized.length`，且仅在当前焦点仍归属本次操作（仍在草稿框、粘贴按钮或按钮失焦后的 `document.body` 且无弹层打开）时恢复草稿框焦点（`focus({ preventScroll: true })`）。
- **统一顶部轻反馈位**：
  - 泛化既有 `.terminal-copy-feedback` 展示函数支持短文案并沿用单一 `copyFeedbackTimer` 归属；保持 Spec 023 `v-if="copyFeedback"` 优先于 `v-else-if="clipboardOffer"` 的规则（轻提示自动消退后，未到期的同一条 `clipboardOffer` 恢复显示）。

---

## 二、实时输入框大段突增自动包裹兜底

### 2.1 触发前提与最小侵入约束
- **保留 `<input type="search">` 结构**：不替换为 `<textarea>`，不改变既有哨兵字符（`\u200b`）、回车提交（`enterkeyhint="send"`）、普通单字/短词同步与 Spec 018 混合预编辑+原生粘贴丢弃规则；
- **仅在终端开启 bracketed paste（`term.value?.modes.bracketedPasteMode === true`）时生效**：未开启 `?2004h` 时一律走原有 `syncRealtime`；
- **纯函数突增判定（`web/src/mobile-input.ts`）**：
  - 仅针对**单次实际插入片段**判定，绝不按整个输入框累计长度或保留后缀长度判定（逐字连续敲 40 字、或在已有 40 字后缀前插入 1 字均不得误判）；
  - 判定条件 `isBurstPaste(inserted)`：实际插入片段包含 `\n` 或 `\r`，**或** Unicode 码点长度（`Array.from(inserted).length`）**`>= 32`**。

### 2.2 覆盖路径、区间还原与单次提交语义
1. **非组词 `beforeinput` / `input` 路径**：
   - 既有原生 `paste` 与 `inputType === 'insertFromPaste'` 逻辑保持原样；
   - **`beforeinput` 阶段**（`bracketed && !composition && !event.isComposing` 且 `inputType` 为 `insertText`、`insertReplacementText` 或 `''`）：
     - 仅当 `inputType === 'insertText'`（替换范围明确为当前可见选区，**不**提前拦截可能替换光标前单词的 `insertReplacementText` 或 `''`）、`event.cancelable` 为真，且 `data = event.data ?? event.dataTransfer?.getData('text/plain') ?? ''` 命中 `isBurstPaste(data)` 时，才调用 `event.preventDefault()`、熄灭 `ctrlSticky`，经 `finishRealtimePaste(pasteEdit(synced, selection, data, true))` 包裹发送（阻止后续 `input`，杜绝双发）；
     - 其余情形（`insertReplacementText`、`''`、不可取消或无 `event.data` 的 `insertText`）一律记录带当前 `inputGen` 与明确来源标识（区分于原生 `insertFromPaste`）的前置去哨兵选区，交由随后的 `input` 阶段对应分支判定；原生 `insertFromPaste` 分支只消费来自 `beforeinput(insertFromPaste)` 的前置记录，绝不误消费普通编辑记录（无匹配记录时沿用 Spec 018 的无前置记录路径）。
   - **`input`（`realtimeEdit`）阶段**（`bracketed && !composition && !event.isComposing` 且 `type` 为 `insertText`、`insertReplacementText` 或 `''`）：
     - 沿用 `inputText` / `inputSelection` 去哨兵并结合同一 `inputGen` 且来源匹配的前置选区、`event.data`、当前光标与最终 DOM 文本还原单一编辑区间 `(start, end, inserted)`（纯删除或无法可靠还原区间时回落既有 `syncRealtime`）；
     - 仅按实际插入段 `inserted` 判定 `isBurstPaste(inserted)`：命中时熄灭 `ctrlSticky` 并经 `finishRealtimePaste(pasteEdit(synced, { start, end }, inserted, true))` 发送（保留后缀位于 `\x1b[201~` 之外）；未命中回落 `syncRealtime(input)`。
2. **组词提交（`compositionend` → `flushComposition`）路径**：
   - 从去哨兵后的 `synced` 与当前输入框文本定位单一替换区间 `(start, end, inserted)`：纯删除走原 `syncRealtime`，明确的中段替换允许含删除且仅对插入片段 `inserted` 计数（保留的尾部后缀绝不计入字数）；
   - 若 `bracketed === true` 且 `isBurstPaste(inserted)` 命中：熄灭 `ctrlSticky`，调用 `pasteEdit(synced, { start, end }, inserted, true)` 发送（保留后缀位于包裹外），**保持 `flushComposition` 的 `boolean` 成功返回值语义**；
   - **单次提交与去重基线**：当 `flushComposition` 经突增包裹提交成功后，记录本轮已提交的 DOM 镜像/代际或清除待处理的重复尾 `input`，确保在 `flushComposition` 先行执行后若浏览器再派发同一次组词的最终 `input` 事件，绝不重复发送同一文本。
- **已知平台边界（合成事件 vs 真机）**：Playwright 验收可精确验证上述三条事件路径与线协议字节序；真机上微信输入法等第三方键盘的事件顺序与换行保留取决于系统/输入法实现，若单行 `<input>` 在浏览器派发事件前已剥离 `\n`，剩余文本需达到 `32` 码点才触发兜底包裹，需 100% 保留多行换行时使用 §1 的一键「粘贴」按钮或展开多行输入条。

---

## 三、移动端底部快捷栏按键排布调整（版本 1）

保持单行横向滚动 + 右侧固定区结构（不新增双行展开态，不额外挤占软键盘弹起后的纵向终端高度）：

### 3.1 按钮布局与精确语义
- **左侧横向滚动区（`aria-label="终端快捷键"`），严格按以下顺序排列（共 9 键）**：
  1. **`⇧↵`**：`aria-label="Shift+Enter"`，`title="换行（Shift+Enter）"`，点击发送 CSI u 序列 `\x1b[13;2u`：
     - **未结束组词保护**：若实时框存在未结束的 IME 组词（`composition && !composition.ended`），保留用户预编辑文本，本次**不发送**也不清空镜像；
     - **已结束组词与非空尾差**：若存在已结束组词先 flush；若实时框存在未同步的普通尾差，按纯文本同步成功后再发送 `\x1b[13;2u`（**不被**粘性 `Ctrl` 劫持为控制字符）；空尾时直接发送 `\x1b[13;2u`；
     - 发送后重置实时框镜像，移动端**不** `blur()` 收起键盘（便于换行后继续输入）；
     - 区分草稿框：工具栏 `⇧↵` 按钮向远端终端发送 `\x1b[13;2u`；多行草稿框内的物理 `Shift+Enter` 继续仅在本地草稿插入换行（保持 `S9` 契约）。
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
- 在 `360×800` 与 `375×812` 移动视口（零横向安全区、`16px` 根字号）下：
  - 右侧固定区 2 个 `44×44px` 按钮固定可见、不换行；
  - 左侧滚动区在 `scrollLeft === 0` 时，`⇧↵`、`Tab`、`Ctrl+C`、`Ctrl` 四个按键须完整落在**左侧滚动容器可视边界内**（不被滚动容器右边缘裁切），其余 5 键（`↑ ↓ ← → Esc`）可流畅横滑触达；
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
   - `burstPasteAfterInput` / 替换区间提取：逐字累加超过 32 字不误判、已有 40 字后缀前插入 1 字不误判（仅对插入段计数）、中段替换为 32+ 码点正确输出 `pasteEdit(..., true)` 且保留后缀在 `\x1b[201~` 之外、纯删除走原同步、含哨兵 `\u200b` 偏移准确、`bracketed=false` 回落原同步、内部 `\x1b[200~`/`\x1b[201~` 被剥离；
   - `pnpm --dir web build` 编译通过。
2. **隔离环境 Playwright 专项与双主题移动实拍**：
   - **一键「粘贴」按钮**：
     - 收起多行输入条且 `?2004h` 开启时，点击「粘贴」读取含多行中文与 `\r\n`/`\n` 的剪贴板内容，断言 PTY 收到完整 `\x1b[200~...\x1b[201~`（换行归一为 `\r`）且熄灭粘性 `Ctrl`；
     - 展开多行输入条时，点击「粘贴」将 `\r\n`/`\r` 归一为 `\n` 插入草稿框指定光标位置、光标落在归一化 UTF-16 结尾且在 `reconnecting` 期间仍可用，并在本地进入终态（`ended`/`authExpired`）时禁用/丢弃；
     - 未结束 IME 组词期间点击「粘贴」（直发与草稿双模式），断言保留预编辑文本、不读取剪贴板也不发字节；
     - 空剪贴板显示「剪贴板为空」、权限拒绝或删除 `navigator.clipboard.readText` 显示「无法读取剪贴板」且 PTY 0 字节，并断言轻提示结束后未到期的 `clipboardOffer` 恢复显示；
     - 独占忙态与失效释放：在途 `readText()` 期间连点不双发；切换输入模式/会话/重连（直发）/终态后立即释放忙态使新模式可立即发起新粘贴，旧请求滞后结束既不串台也不误释放新请求忙态；
   - **实时框大段突增兜底**：
     - `?2004h` 开启下分别测试：① 可取消 `beforeinput(insertText)`；② `insertReplacementText` 与不可取消 `beforeinput + input`（含中段替换与哨兵）；③ `compositionend`（含 `synced` 非空、中段替换、纯删除、已有 40 字后缀前插 1 字负例、以及先行 flush 后晚到的最终 `input` 去重），断言命中时 PTY 仅收到单份 `\x1b[200~...\x1b[201~` 且后缀在包裹外、负例均走普通实时流；
     - 模拟普通打 `/`、`/copy`、逐字连续敲 40 字符与 15 字拼音上屏，断言均不包裹 `\x1b[200~`；
   - **快捷栏排布与 `⇧↵` 验证**：
     - 断言左侧 9 键顺序严格为 `⇧↵`、`Tab`、`Ctrl+C`、`Ctrl`、`↑`、`↓`、`←`、`→`、`Esc`（上排无 `Enter`），右侧固定区为 `粘贴`、`输入条`；
     - 点击 `⇧↵` 分别验证：空尾直发 `\x1b[13;2u`；有未发尾差且粘性 `Ctrl` 点亮时纯文本同步尾差后再发 `\x1b[13;2u`；未结束组词时保留预编辑且本次不发；移动端不 `blur()` 实时框；草稿框物理 `Shift+Enter` 仍只插本地换行；
     - 深/浅双主题 × `360×800` 与 `375×812` 移动视口实拍截图（默认态、多行输入条展开态、轻提示态），在 `scrollLeft === 0` 时量化断言 `⇧↵`、`Tab`、`Ctrl+C`、`Ctrl` 完整落在**左侧滚动容器可视区内**（`btn.left >= scrollRect.left && btn.right <= scrollRect.right`），右侧 `粘贴`、`输入条` 完整落在视口内无重叠，快捷栏无折行且整页零横向溢出。
3. **既有回归**：
   - 原样运行 `tests/limet-reconnect-browser-test.mjs` 验证 `S1–S10`（含 `S9` 移动视口全断言）全部通过。
