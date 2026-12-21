# 浏览器回归

使用 Node.js 24、pnpm、Go、hc（herdr-core 0.1.23）和 Playwright Chromium。可设置 PLAYWRIGHT_MODULE 指向 Playwright 的 index.mjs。默认使用本机 4040 和 4042 端口，改用 PORT 可同时调整网关与中继端口。

在仓库根目录执行以下命令。

```sh
mkdir -p .runtime
pnpm --dir web test
pnpm --dir web build
CGO_ENABLED=0 go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-034" ./server
LIMPET_HOME="$HOME/.limpet-dev" go test -race -count=1 ./server
SERVER_BIN="$PWD/.runtime/limpet-server-034" node tests/limet-reconnect-browser-test.mjs
rm "$PWD/.runtime/limpet-server-034"
```

脚本为每轮运行生成独立的 HC_SESSION、四项 XDG 目录和 ~/.limpet-dev 下的数据子目录。核对 core.id 后才连接测试网关，结束时按创建清单回收终端，核实对照终端仍在运行后停止隔离实例。请勿对正式服务执行清理命令。

覆盖重连、心跳、登录失效、终态与自动恢复、项目文件、移动输入、草稿与附件、宽度、常亮、父子终端、跨端已读和模板。移动视口和 IME 由 Chromium 模拟，实际软键盘与物理防息屏仍需真机确认。
