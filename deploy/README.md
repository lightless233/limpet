# Limpet 正式安装

开发仓库只用于开发。正式运行的产物装在独立目录（默认 `/opt/limpet`），里面只有两样：

- `limpet-server`：发布二进制。前端页面内嵌其中，带版本号（`limpet-server version`）。
- `limpet-server.service`：systemd 用户级服务单元。

运行前需准备本机 `herdr-core` 和 `hc`，用 `hc server status` 核对实例。服务运行时不依赖仓库路径或 git 远程。

**注意：执行 `deploy/install.sh` 会直接启用并启动正式服务**，它经 Tunnel 对外可达。上线时机由你决定。

## 首次安装

1. 创建安装目录（只需一次，需要 root）：

   ```sh
   sudo mkdir -p /opt/limpet && sudo chown $USER: /opt/limpet
   ```

2. 上线前确认 Tunnel 域名在 Cloudflare Access 之后。Limpet 自身不做认证，全靠 Access 挡在前面：

   ```sh
   curl -sI https://<域名>/api/term    # 期望 302，Location 指向 *.cloudflareaccess.com
   ```

3. 在仓库根目录执行 `deploy/install.sh`。脚本先构建前端，再用 `CGO_ENABLED=0` 构建内嵌页面的网关，生成单元并启动服务。

## 升级

更新代码后再次执行安装脚本。已有 `herdr-core` 终端独立运行。若旧 `~/.local/bin/limpet` 软链指向本次安装的 `limpet-server`，脚本会删除该软链。其他同名文件和链接保留。

查看线上版本：`/opt/limpet/limpet-server version`。

## 本地终端

本地改用 `hc`。用 `hc ls` 列出活终端，`hc attach t1` 接回指定终端。网关默认连接 `${XDG_RUNTIME_DIR:-/run/user/<uid>}/herdr-core/default.sock`，可通过 systemd 用户单元的环境变量 `LIMPET_HERDR_SOCKET` 覆盖。上游离线时会话接口返回 503，网关自动重连。

## 日常操作

| 操作 | 命令 |
| --- | --- |
| 状态 | `systemctl --user status limpet-server` |
| 停止 / 启动（不影响已有会话） | `systemctl --user stop limpet-server` / `systemctl --user start limpet-server` |
| 重启 | `systemctl --user restart limpet-server` |
| 日志 | `journalctl --user -u limpet-server -f` |
| 会话列表 | `curl -s 127.0.0.1:13000/api/term` |

WSL 启动后服务自启（依赖已启用的 linger）。

## 端口

默认监听 `127.0.0.1:13000`。改端口：`LIMPET_PORT=端口 deploy/install.sh`，Tunnel 路由要同步改。

## 环境与数据

网关单元保留安装时的 LANG、WSL 与 WSLg 变量及 Windows PATH 快照。终端程序环境由 `herdr-core` 和 Shell 配置决定。

正式网关在 `~/.limpet` 保存 server.lock、limpet.db 和 uploads/。开发时同时使用 `LIMPET_HOME=~/.limpet-dev` 和独立的 `LIMPET_HERDR_SOCKET`。

## 卸载

```sh
systemctl --user disable --now limpet-server
rm ~/.config/systemd/user/limpet-server.service
systemctl --user daemon-reload
rm -rf /opt/limpet
```

会话数据 `~/.limpet` 不会被动到；确认不再需要时自行删除。
