# Spec 015：PC Web 侧边栏自由调宽与收起图标轨（Icon Rail）

- 日期：2026-12-01
- 状态：待评审
- 关联与范围：
  - 仅针对桌面双栏布局（视口宽 `>= 1024px`，对应现有 Tailwind `lg:` 断点）；移动端与窄屏（`< 1024px`）单栏列表 ↔ 终端切换交互保持完全不变；
  - 零后端改动：不修改 `server/`、`go.mod`、`go.sum` 及任何 HTTP / WebSocket 协议，偏好仅存浏览器 `localStorage`；
  - 保留既有 [Spec 010](010-2026-11-28-workspace-grouping-and-preset-launch.md) 工作区分组/排序、[Spec 012](012-2026-11-30-harness-status-and-attention-indicators.md) Harness 状态感知与提示、[Spec 014](014-2026-12-01-canvas-touch-selection.md) 移动端画布选区及全部桌面端终端交互契约。
- 代码实况基线（编写前核对）：
  - `web/src/App.vue:69` 当前写死 `lg:grid-cols-[18rem_minmax(0,1fr)]`（`288px`），无调宽或收起状态；
  - `web/src/style.css:302-304` 的桌面端快速切换弹窗 `.terminal-switcher` 写死 `left: calc(18rem + max(0.5rem, env(safe-area-inset-left)))`，调宽/收起后必须同步跟随；
  - `web/src/components/TerminalView.vue:713-739` 与 `:830-842` 在 PC 端（`!coarsePointer.matches`）由 `ResizeObserver` 每帧（`requestAnimationFrame`）触发 `fit()` 并向 WebSocket 发送 `{"type":"resize","cols":...,"rows":...}`，若拖拽期间不暂缓会造成密集 PTY `SIGWINCH` 风暴；
  - `web/src/components/SessionList.vue:663-685` 顶栏在 `288px` 默认宽度下仅余约 `20px` 水平空间，新增收起按钮及支持 `200px` 窄展开态时须防止溢出换行；
  - `tests/limet-reconnect-browser-test.mjs:327` 断言 `page.getByRole('complementary', { name: '会话列表' }).getByRole('button', { name: '刷新页面' })`，侧栏在所有形态（含图标轨）均须保留 `<aside aria-label="会话列表">` 及 `authExpired` 下的可见「刷新页面」按钮。

## 目标

让 PC Web 用户能够自由拖拽调整左侧会话侧边栏宽度，并可一键或拖过阈值收起为仅占一列图标的紧凑图标轨（Icon Rail），在最大化终端可视面积的同时，保持多会话的快速辨识、状态感知、一键切换与新建能力，且拖拽过程中不向后端 PTY 产生 `resize` 风暴。

## 一、宽度模型、吸附滞回与持久化

### 1.1 桌面双栏宽度常量与边界

| 参数 | 约定值 | 说明 |
| --- | --- | --- |
| 默认展开宽 `DEFAULT_WIDTH` | `288px` | 与现有 `18rem` 视觉一致，升级后默认布局无突变 |
| 展开最小宽 `MIN_EXPANDED_WIDTH` | `200px` | 展开态可自由停驻的最小宽度 |
| 展开最大宽 `MAX_EXPANDED_WIDTH` | `480px` | 展开态硬上限 |
| 主区域保底宽 `MIN_MAIN_WIDTH` | `360px` | 保证右侧终端/空态主区始终可读可用 |
| 图标轨固定宽 `RAIL_WIDTH` | `56px` | 收起态（Icon Rail）固定列宽 |
| 拖窄吸附收起阈值 `SNAP_COLLAPSE_THRESHOLD` | `120px` | 展开态左拖目标宽 `< 120px` 时吸附收起为 `56px` |
| 拖宽吸附展开阈值 `SNAP_EXPAND_THRESHOLD` | `144px` | 收起态右拖目标宽 `>= 144px` 时吸附展开（`24px` 滞回带宽，防止边界抖动） |

- **视口动态上限**：任意桌面视口宽 `viewportWidth` 下，有效展开上限为：
  `maxExpanded = Math.max(MIN_EXPANDED_WIDTH, Math.min(MAX_EXPANDED_WIDTH, Math.floor(viewportWidth * 0.5), Math.floor(viewportWidth - MIN_MAIN_WIDTH)))`。
- **有效渲染宽度**：
  - 当桌面端且 `collapsed === true`：`effectiveWidth = RAIL_WIDTH`（`56px`）；
  - 当桌面端且 `collapsed === false`：`effectiveWidth = clamp(storedWidth, MIN_EXPANDED_WIDTH, maxExpanded)`；
  - 仅改变浏览器窗口大小时只夹逼**渲染宽**，不覆写已持久化的 `storedWidth`（窗口拉宽回大屏后可恢复用户原设宽度）。

### 1.2 拖拽、双击与一键切换交互

- **拖拽分隔条**：
  - 仅在 `>= 1024px` 桌面双栏下显示，采用独立覆盖在侧栏右缘 `1px` 边框之上的 `6px` 不可见命中热区（`left: calc(var(--limpet-sidebar-width, 18rem) - 3px)`），**不额外占用网格列宽**，悬停、键盘聚焦或拖动时居中呈现 `2px` `--limpet-accent` 高亮线，`cursor: col-resize`，`touch-action: none`；
  - 使用 Pointer Events（仅响应主指针/鼠标左键）+ `setPointerCapture`；指针水平位移达到 `>= 3px` 后才正式进入拖拽态（避免与双击冲突）；
  - 拖拽基准从 `startRenderedWidth + (ev.clientX - startX)` 计算，按下瞬间零跳变；
  - **阻力与滞回**：
    - 展开态左拖在 `[120px, 200px)` 区间时，侧栏停在 `200px` 给予阻力感；低于 `120px` 实时预览切换为 `56px` 图标轨；
    - 收起态右拖在 `[56px, 144px)` 区间时保持 `56px`；达到 `>= 144px` 立即展开并跟手至 `clamp(Math.max(200, rawWidth), 200, maxExpanded)`；
  - **记忆展开宽保护**：记录拖拽起手前的展开宽度 `savedExpandedWidth`；若拖拽最终以**收起态**松手，保留原 `savedExpandedWidth` 不被拖窄过程的 `200px` 覆盖，后续一键展开时恢复原宽；若以**展开态**松手，则将最终展开宽度持久化为新的 `storedWidth`；
  - **拖动期全局交互隔离**：拖动期间在根布局层置全局 `cursor: col-resize` 与 `user-select: none`，防止快速扫过终端画布误选终端文字；
  - **取消与异常收口**：拖动期间按 `Escape`（捕获阶段消费，不透传给终端或实时框）或触发 `pointercancel` 时，立即恢复拖拽前的 `{ width, collapsed }` 并退出拖拽态；`lostpointercapture` 或组件卸载时必须确保清理监听并归零拖拽标志，绝不将终端卡死在暂缓 `fit` 状态。
- **双击分隔条**：
  - 当前为收起态：展开至记忆的 `storedWidth`（夹逼后）；
  - 当前为展开态：重置 `storedWidth` 为 `DEFAULT_WIDTH`（`288px`）。
- **一键收起 / 展开按钮**：
  - 展开态侧栏顶栏提供「收起侧边栏」按钮（仅 `lg:` 桌面端可见）；图标轨顶栏提供「展开侧边栏」按钮；
  - 切换只改 `collapsed`，完整保留 `storedWidth`。
- **键盘无障碍（`role="separator"`）**：
  - 分隔条具备 `role="separator"`、`aria-orientation="vertical"`、`tabindex="0"`、`aria-label="调整侧边栏宽度"`、`aria-valuemin="56"`、`aria-valuemax`（当前 `maxExpanded`）、`aria-valuenow`（当前 `effectiveWidth`）；
  - `ArrowLeft` / `ArrowRight` 按 `16px`（按住 `Shift` 为 `48px`）步进调宽：展开态已在 `200px` 时按 `ArrowLeft` 收起为图标轨；收起态按 `ArrowRight` 展开回记忆宽；
  - `Enter` / `Space` 切换收起/展开；`Home` 收起为图标轨；`End` 展开并重置为 `288px`。

### 1.3 持久化、多标签同步与响应断点

- `localStorage` 键名：`limpet.sidebar-layout`，JSON 结构：`{"width": 288, "collapsed": false}`；
- 缺省、损坏 JSON、非法字段类型或非有限数值均安全回退到 `{ width: 288, collapsed: false }`；存储读写异常（如隐私模式/配额满）静默降级为仅当前页内存生效；
- 监听 `window` 的 `storage` 事件，与同源其他标签页实时同步侧栏宽度与收起态（遵循现有 `web/src/theme.ts` 模式）；
- 窄屏回退（`< 1024px`）：无论桌面端 `collapsed` 是否为 `true`，视口低于 `1024px` 时一律按现有单栏全宽展开模式渲染 `SessionList` 并隐藏分隔条与收起按钮，且不改动 `localStorage` 中的桌面偏好；窗口重新拉宽至 `>= 1024px` 时自动恢复桌面状态。

## 二、跨层联动：布局单一真相源与 PTY Resize 暂缓契约

### 2.1 CSS 自定义属性单一真相源

- 桌面双栏根容器（`App.vue` 根布局）维护 `--limpet-sidebar-width: <effectiveWidth>px`（默认值 `18rem`）；
- `@media (min-width: 1024px)` 下：
  - 根网格列模板使用 `grid-template-columns: var(--limpet-sidebar-width, 18rem) minmax(0, 1fr)`；
  - 终端快速切换弹窗 `.terminal-switcher` 改用 `left: calc(var(--limpet-sidebar-width, 18rem) + max(0.5rem, env(safe-area-inset-left)))`，彻底消除写死 `18rem` 的偏移脱节。

### 2.2 拖拽期终端重排暂缓（零 PTY `SIGWINCH` 风暴）

- `App.vue` 向 `TerminalView.vue` 传递 `sidebarResizing: boolean` prop（仅在分隔条主动拖拽期间为 `true`；点击收起/展开、双击重置、键盘步进均不置 `true`）；
- **拖拽进行中（`sidebarResizing === true`）**：
  - 侧栏与主区网格宽度实时跟手变化；
  - 非锁定宽模式下，`TerminalView.vue` 的 `scheduleFit()` 检测到 `sidebarResizing === true` 时暂缓执行 `fit()` 与 WebSocket `resize` 上报，仅置挂起标记（沿用既有 `pinching` / `pendingFitAfterPinch` 机制）；
  - 锁定原宽模式（`lockedWidth === true`）本身不发送 PTY `resize`，其本地横向滚动范围 `horizontalRange` 与 `syncRail()` 正常维持一致。
- **拖拽结束瞬间（`sidebarResizing: true -> false`）**：
  - 若存在挂起标记且当前连接有效、未锁宽，立即触发一次 `scheduleFit(connection, true)`，完成 xterm 重排并最多发送 **1 次** `{"type":"resize","cols":...,"rows":...}`（若行列数未变，既有 `fitLayout()` 自动跳过冗余发送）；
  - 连接销毁、重连换代或组件卸载时重置挂起标记。

## 三、展开态窄宽自适应（`200px ~ 288px`）

- 在 `<aside class="session-list">` 上声明 CSS 容器查询（`container-type: inline-size; container-name: sidebar;`），确保展开态在 `200px ~ 480px` 任意宽度下零横向溢出、顶栏不折行：
  - **默认宽（`288px`）容纳收起按钮**：桌面端顶栏按钮组采用紧凑等宽图标按钮（如 `28px` 最小宽，仅限桌面端 `lg:` + `(pointer: fine)`，不影响触屏 `44px` 热区）或等效预算，确保 `288px` 下「`>_ Limpet` + `↻` + `☀` + `+ 新建 | ▾` + `收起`」单行宽松不挤出；
  - **中窄展开（约 `<= 274px`）**：经 `@container sidebar` 隐藏新建按钮内的「新建」文字（保留 `+` 与 `▾`，按钮保有 `aria-label="新建会话"` 与 `title="新建会话"`）；
  - **极窄展开（约 `<= 244px`，覆盖 `200px ~ 244px`）**：进一步隐藏 `Limpet` 品牌文字（保留 `>_` 品牌图标），适度收紧列表外边距与缩进，保证 `200px` 下会话名与状态可读且零横向溢出。
- 必须确保顶层弹窗（`dialog`、`presetMenu`、`cwdTip`、`railTip`）在 `container-type: inline-size` 下定位依然以视口为基准（利用浏览器 Top Layer 特性，并在浏览器验收中实测核验）。

## 四、图标轨（`56px` 收起态）界面与交互

当且仅当桌面端（`>= 1024px`）且 `collapsed === true` 时，`SessionList` 切换为图标轨渲染（根节点标注 `data-sidebar-mode="rail"`，展开态为 `data-sidebar-mode="expanded"`），仍保持 `<aside aria-label="会话列表">`：

### 4.1 纵向三段结构

1. **顶部固定区**（下边界分隔线）：
   - **展开侧边栏**按钮（`panelOpen` 图标，`aria-label="展开侧边栏"`，`title="展开侧边栏"`）；
   - **新建会话**按钮（`add` 图标，`aria-label="新建会话"`，`title="新建会话"`，`authExpired` 时隐藏；点击直接调用 `openCreate()` 打开新建弹窗，不强制展开侧栏）。
2. **中间可滚动会话轨**（`overflow-y: auto; overscroll-behavior: contain`，滚动时立即收起悬停浮卡）：
   - **`authExpired` 状态**：显示显著告警态的「刷新页面」图标按钮（`aria-label="刷新页面"`，`title="登录已失效，点击刷新页面"`，点击刷新页面，保障可操作性与既有 E2E 契约）；
   - **错误提示态**（存在 `loadError` / `createError` / `closeError` / `orderError`）：顶部显示紧凑告警图标按钮（`alert` 图标，悬停/标题展示错误摘要，点击展开侧栏查看详情或重试）；
   - **工作区分组**：
     - 与展开态共用同一 `workspaces` 顺序；跳过空且未折叠的工作区（例如空「临时工作区」不在轨底留下孤立分隔线）；
     - 相邻可见工作区之间使用轻量水平细分隔线分隔，不额外占据整格图标位；
     - **已折叠工作区（`collapsed.has(group.key)` 且 `group.items.length > 0`）**：渲染 1 个 `40×40px` 文件夹图标块（`folder` 图标 + 右下角会话数角标；若组内存在活跃关注状态，按 `error > blocked > working > done` 优先级在右上角显示微状态点），点击原地展开该工作区组（`setCollapsed(group.key, false)`）；
   - **会话图标块**（未折叠工作区内的每个会话）：
     - 固定 `40×40px` 圆角按钮（`aria-current="true"` 标记当前激活会话，无障碍名包含会话名与状态）；
     - **工具色系**：复用 `command-badge` 的深/浅色双主题色系（`codex` 紫、`agy` 琥珀、`zsh/bash/sh/fish` 蓝、其余灰）作低饱和底色与边框；
     - **中心紧凑首标（Monogram）**：由纯函数从会话名确定性生成：
       - 跳过首部空白与标点，全标点取首字，空串兜底 `?`；
       - 首字符为 CJK / 假名 / 韩文等宽文字：取该 **1 个字符**（如 `部署监控` → `部`）；
       - ASCII 字母数字：按 `-` / `_` / `/` / `.` / 空白分词；若存在第 2 词且以数字开头取「词 1 首字母大写 + 词 2 首数字」（如 `codex-2` → `C2`、`zsh-1` → `Z1`）；否则若有 2 个及以上词取前两词首字符大写（如 `limpet-dev` → `LD`、`codex-fix` → `CF`）；单词取前 2 字符首大写次小写（如 `limpet` → `Li`、`bash` → `Ba`、`a` → `A`）；
     - **状态与选中视觉（延续 Spec 012）**：
       - 当前激活会话带清晰 `--limpet-accent` 选中指示；
       - 存在 `rowStatus(s)` 时复用 `data-session-status` 左 `3px` 状态色条、微染底色与 `.row-effect`（`working` 扫光、`blocked` 呼吸、`done` 完成扫光），并在右上角显示紧凑状态角标（旋转弧 / 呼吸点 / 绿勾 / 红叹号）；无 Harness 状态时，若 `s.attached` 显示小 accent 圆点；
     - **点击语义**：直接触发 `emit('open', s.id, s.name)` 切换终端，**不**强制展开侧栏；图标轨内不渲染排序手柄、重命名与关闭按钮（避免 `56px` 内误触关闭）。
3. **底部固定工具区**（上边界分隔线，`authExpired` 时隐藏）：
   - **刷新列表**图标按钮（刷新中旋转）；
   - **深浅色切换**图标按钮（`sun` / `moon`）。

### 4.2 图标轨右侧悬停详情浮卡

- 使用原生 `popover="hint"` + `role="tooltip"`（遵循 WCAG 1.4.13：可 `Escape` 驳回、指针移入浮卡不消失、聚焦/悬停期间持久可见，且绝不抢夺焦点）；
- 触发：仅在桌面鼠标悬停（`pointerType === 'mouse'`）或键盘聚焦（`:focus-visible`）会话块 / 折叠工作区块时延迟约 `150–180ms` 弹出；
- 定位：锚定在目标图标块右侧（`left = rect.right + 8`，垂直与目标对齐并夹逼在视口 `[8, innerHeight - height - 8]` 内），不遮挡图标轨本身；
- 内容：
  - 会话块浮卡：完整会话名、当前状态标签（复用 `SessionStatus` 或 `使用中` / `空闲`）、所属工作区名、命令标签与创建时间；
  - 折叠工作区浮卡：工作区名、会话数与完整路径（`group.key || '~'`）；
- 收口：指针移出、失焦、`Escape`、列表滚动、点击打开会话、切换 `isRail` 或开始拖拽分隔条时立即隐藏，且与展开态 `cwdTip` 互斥不重叠。

## 五、非目标

- 后端 Go 代码（`server/`、`go.mod`、`go.sum`）与多端服务端同步侧栏宽度；
- 移动端或 `< 1024px` 窄屏的侧栏调宽或图标轨；
- 在图标轨模式下提供行内重命名、关闭或拖拽排序；
- 前端 6 会话 LRU 保活池（单独后续 Spec）；
- 修改既有 `tests/limet-reconnect-browser-test.mjs` 或擅自修改 `~/.limpet-dev/settings.json`；
- 未获用户明确指示前执行 `git push` 或 `deploy/install.sh` 上线。

## 六、验收标准

### 6.1 构建与后端零变动基线

1. **后端零改动**：`server/`、`go.mod`、`go.sum` 无任何修改。
2. **构建与编译通过**：`npm --prefix web test`、`npm --prefix web run build`（`vue-tsc -b` + `vite build`）及内嵌测试二进制 `go build -tags limpet_embed ./server` 全部通过。

### 6.2 纯逻辑单元测试（`web/tests/`）

3. **侧栏布局与首标引擎单测**（`web/tests/sidebar-layout.test.mjs`）：
   - 宽度夹逼：`maxExpandedWidth` 在宽屏与接近 `1024px` 视口下的上限计算、`storedWidth` 越界夹逼且不覆盖原值语义；
   - 拖拽吸附滞回状态机：展开态左拖 `>= 200` 跟手、`[120, 200)` 阻力停 `200`、`< 120` 吸附收起为 `56`；收起态右拖 `< 144` 保持 `56`、`>= 144` 展开至 `>= 200`；拖成收起后保留拖前 `storedWidth`；
   - 持久化容错：缺失/非法 JSON/NaN/非布尔值安全回退默认 `{ width: 288, collapsed: false }`；
   - 首标生成：中文字、带数字后缀（`codex-2` → `C2`、`zsh-1` → `Z1`）、多词连字符（`limpet-dev` → `LD`）、单词（`limpet` → `Li`）、单字符、纯标点与空串；
   - 折叠工作区状态聚合优先级：`error > blocked > working > done`。

### 6.3 自动化浏览器验收与既有回归（`LIMPET_HOME=~/.limpet-dev`）

4. **专项 Playwright 端到端验证（桌面视口 `1440×900` / `1024×768` + 窄屏 `375×812`）**：
   - **默认与自由调宽**：初始 `288px` 顶栏无溢出不换行；向右拖宽至 `420px`、向左拖窄至 `200px`，在 `200px` 下顶栏/列表零横向溢出；刷新页面后精确恢复持久化宽度；双击分隔条重置回 `288px`；
   - **拖拽吸附与一键收起/展开**：展开态从 `340px` 左拖过 `< 120px` 吸附收起为 `56px` 并松手，点击「展开侧边栏」按钮恢复为 `340px`（而非 `200px` 或 `288px`）；从 `56px` 右拖过 `>= 144px` 自动展开；拖动期间按 `Escape` 取消并还原拖前状态；键盘聚焦分隔条用方向键、`Enter`、`Home`、`End` 正常操作；
   - **零 PTY Resize 风暴**：在已连接真实 PTY 的终端上，拦截 WebSocket 帧，连续多步拖拽分隔条（如 15+ 步 `pointermove` 从 `288px` 拖至 `400px` 再松手），断言拖动过程中发出的 `{"type":"resize",...}` 帧数为 **`0`**，松手后发出 **不超过 `1` 帧**且终端列数正确更新；一键收起/展开立即更新终端列数；
   - **图标轨功能与视觉**：验证 `56px` 图标轨下会话首标、工具色系、选中态、Spec 012 状态角标与动效类；鼠标悬停图标块右侧弹出详情浮卡且指针移入浮卡不消失、按 `Escape` 或滚轨立即隐藏；点击会话块直接切换终端不强制展开侧栏；点击已折叠工作区文件夹图标原地展开该组；点击 `+` 打开新建弹窗；验证 `.terminal-switcher` 弹窗左偏移在 `56px` / `288px` / `400px` 下均紧贴侧栏右缘对齐；深浅两套主题下对比度清晰；
   - **窄屏与 `authExpired` 零回归**：桌面收起为 `56px` 后将视口缩至 `375×812`，确认列表恢复全宽展开且无分隔条，拉回 `1440×900` 后恢复 `56px` 图标轨；验证图标轨下 `authExpired` 态仍可见可点「刷新页面」按钮；
   - **Top Layer 定位核验**：在 `container-type: inline-size` 下验证新建弹窗、预设菜单、`cwdTip` 与 `railTip` 均未被裁切或偏移错位。
5. **既有回归全绿**：使用同轮内嵌测试二进制**原样运行** `tests/limet-reconnect-browser-test.mjs`（S1–S10）全部通过；清理临时脚本与 `.runtime/` 测试产物，不污染正式 `~/.limpet`。

### 6.4 人工观感与手感验收（自动化通过后由用户确认）

6. 实际桌面浏览器（浅色/深色主题）体验拖拽阻力与滞回吸附手感、窄展开态（`200–288px`）与 `56px` 图标轨信息密度及悬停浮卡延迟节奏。
