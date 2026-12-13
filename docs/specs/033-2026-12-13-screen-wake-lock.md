# Spec 033 屏幕常亮（Screen Wake Lock）

## 目标与范围

在手机 PWA 等前台盯着 Agent 运行的场景下，防止系统自动变暗和息屏；在普通浏览器标签页默认不干预休眠，避免忘关页面导致长期耗电。

本期为纯前端改动，使用浏览器原生 Screen Wake Lock API（`navigator.wakeLock`），不改动后端、协议或服务部署，也不引入隐藏视频播放等 hack。

## 行为与契约

1. **生效范围与默认策略**
   - 屏幕常亮作用于**整个 Limpet 应用前台期间**（包括会话列表与所有终端会话视图），由应用级共享模块（`web/src/wake-lock.ts`，与 `web/src/theme.ts` 同级模式）统一管理。
   - **默认状态（未手动设置过时）**：
     - PWA 独立运行模式（`matchMedia('(display-mode: standalone)').matches` 或 iOS `navigator.standalone === true`）下**默认开启**；
     - 普通浏览器标签页下**默认关闭**。
   - **设备级持久化**：仅在用户显式切换开关时写入 `localStorage`（不在初始化时写回默认值）；遵循 `web/src/theme.ts` 既有写法读写存储。跨同源标签页同步非必需，不强制处理。

2. **Wake Lock 生命周期与竞态保护**
   - 开启且页面处于前台（`document.visibilityState === 'visible'`）时调用 `navigator.wakeLock.request('screen')` 持锁；用户切到关闭时释放已持有的锁。关闭页面依赖浏览器原生释放，不额外引入根组件卸载清理状态机。
   - 切后台、锁屏等导致系统自动释放锁时清空当前持有态；页面重新回到前台（`visibilitychange` 变为 `visible`）且开关仍为开启时，自动重新申请。
   - **iOS / WebKit 首次手势补偿**：若页面内首次自动 `request('screen')` 被拒绝（如 WebKit 首次申请要求 transient user activation）且开关仍为开启，则挂一次性的用户交互重试（`pointerup` / `keydown` 任一触发即移除临时监听并在可见时重试一次；用户切到关闭时同步移除）；本次重试后不再重复挂监听，避免省电模式等持续拒绝场景下反复重试。
   - 同一时刻不并发发起重复的 `request('screen')`。若在异步 `request('screen')` 尚未返回期间用户关闭了开关或页面已隐藏，待该 Promise 落地后必须立即释放返回的锁，不得泄漏持有态。
   - `request('screen')` 被拒绝（如系统省电模式、低电量或非安全上下文）或浏览器不支持 `navigator.wakeLock?.request` 时，安静降级，不抛未捕获异常、不弹打扰提示、不设自动轮询重试。

3. **设置入口与视觉一致**
   - 在终端顶栏「终端工具」弹窗（`TerminalView` 的 `.terminal-tools`）中、紧邻「主题」下方增加一行「屏幕常亮」，复用现有 `.terminal-setting` 与 `.segmented` 两态分段按钮（`关闭` / `常亮`，带 `aria-pressed`），不占用顶栏与底栏空间。
   - 当浏览器不支持 `navigator.wakeLock?.request` 时，禁用这两个按钮（`:disabled="!wakeLockSupported"`）。
   - 不在会话列表页重复添加第二套开关入口。

## 非目标

- 不引入 NoSleep.js 或隐藏 `<video>`/`<audio>` 等兼容 hack；
- 不新增顶栏常亮图标按钮、电量提示、后台保活或跨标签页同步；
- 不为 `localStorage` 异常或根组件卸载设计额外契约、状态机或专属测试；
- 不修改现有 `tests/limet-reconnect-browser-test.mjs` 的 `S1–S10` 既有顶栏/壳层契约。

## 验收标准

1. **前端单元测试（`npm --prefix web test`）**：
   - 默认值判定：standalone 模式（含 `navigator.standalone`）默认开启、普通浏览器默认关闭；显式持久化后优先读取存储值；
   - 生命周期与竞态：开启且前台时申请一次锁；重复触发不并发多申；异步申请中途关闭开关或切到隐藏后，落地即调用 `release()`；系统触发 `release` 事件后切回 `visible` 自动重申；首次自动申请被拒时在首次用户交互（`pointerup`/`keydown`）触发一次性重试、不循环重挂且关闭开关时清理监听；`request()` 拒绝或不支持 `navigator.wakeLock` 时安静降级不抛错。
2. **前端构建与浏览器回归**：
   - `npm --prefix web run build` 通过；
   - 在浏览器回归中验证「终端工具」弹窗内「屏幕常亮」两态按钮切换、`aria-pressed`、刷新持久化及 standalone 模式默认开启；确认 `S1–S10` 零回归。
3. **真机确认边界（单独报告）**：
   - Android Chrome PWA 与 iOS Safari PWA 前台常亮、切后台/锁屏释放及回前台自动恢复（以真机系统行为为准）。
