# Limpet

[简体中文](./README.md) | English | [For AI Agents](./README.AGENT.md)

Limpet is a single-user Web terminal gateway for Linux and WSL2. It connects desktop and mobile browsers to local `herdr-core` terminals.

The pure Go binary embeds a Vue 3 and xterm.js frontend. SQLite stores local names, settings and workspace order.

---

## Features

- **Persistent terminals**. `herdr-core` keeps programs running across gateway restarts.
- **Shared sessions**. Use `hc` or the browser to attach, view child terminals, and synchronize read status.
- **Lock Width mode**: Keep mobile viewers from shrinking wide desktop/CLI TUI layouts. When enabled, mobile clients send input at zero resize ownership and render the remote PTY's exact `cols×rows` with smooth 2D scrolling and a dedicated horizontal pan rail.
- **Mobile-friendly terminal & PWA**:
  - Cohesive dark obsidian palette with explicit CJK sans-serif and monospace font stacks;
  - Installable standalone PWA (`manifest.json` configured with credentialed fetch behind auth proxies);
  - Adjustable terminal font size (`10–18px`, persisted per device);
  - Tap the terminal to type directly. The shortcut row folds away and scrolls horizontally. Tap Draft for full-screen editing. Enter inserts a newline and only the Send button submits the draft;
  - Desktop dual-pane workspace (`≥64rem`) and mobile quick session switcher;
  - Automatic WebSocket reconnect with silent-drop heartbeat watchdog and screen redraw.

---

## Security Model

Limpet implements **no built-in authentication** and binds to `127.0.0.1` by default:

- Never expose Limpet directly to the public internet or untrusted networks without an authenticating proxy.
- Put it behind **Cloudflare Tunnel + Cloudflare Access**, Tailscale/WireGuard, or another reverse proxy enforcing authentication and WebSocket support.

---

## Prerequisites

- **OS**: Linux or WSL2 (`systemd --user` with linger enabled for production service management)
- **Backend**. Go (see `go.mod`) and a local `herdr-core` with the `hc` CLI (tested with 0.1.23).
- **Frontend build**: Node.js + `pnpm` (compile-time only; `dist/` is embedded into the Go binary via `//go:embed`)

---

## Quick Start

### 1. Local Development / Trial Run

Set `LIMPET_HERDR_SOCKET` to the socket of a separate development core before starting the gateway.

```sh
# 1. Build frontend assets into web/dist
cd web && pnpm install --frozen-lockfile && pnpm build && cd ..

# 2. Build single binary with embedded frontend
mkdir -p ~/.limpet-dev
CGO_ENABLED=0 go build -tags limpet_embed -o ~/.limpet-dev/limpet-server ./server
: "${LIMPET_HERDR_SOCKET:?Set the development core socket}"

# 3. Start local server with an isolated data directory (listens on 127.0.0.1:4040)
LIMPET_HOME=~/.limpet-dev LIMPET_HERDR_SOCKET="$LIMPET_HERDR_SOCKET" ~/.limpet-dev/limpet-server
```

Open `http://127.0.0.1:4040`. `LIMPET_HOME` isolates local data only. Without a socket override, the gateway uses `${XDG_RUNTIME_DIR:-/run/user/<uid>}/herdr-core/default.sock`.

### 2. Production Deployment (`systemd --user`)

See [deploy/README.md](./deploy/README.md) (Chinese) or [README.AGENT.md](./README.AGENT.md) (English operational guide) for full instructions. Summary:

```sh
# One-time install directory creation
sudo mkdir -p /opt/limpet && sudo chown "$USER": /opt/limpet

# Build and start on 127.0.0.1:13000 (override with LIMPET_PORT)
./deploy/install.sh
```

> `127.0.0.1:13000` is the default production address and can be customized via `LIMPET_PORT=<port> ./deploy/install.sh` (direct foreground/dev runs default to `127.0.0.1:4040` via `LIMPET_ADDR`). Running `deploy/install.sh` immediately enables and starts the production service—ensure your auth proxy / Cloudflare Access is active beforehand if routed externally.

---

## Remote Access: Cloudflare Tunnel + Access

Cloudflare Zero Trust lets you expose Limpet safely over HTTPS/WSS without opening inbound firewall ports:

1. **Configure Cloudflare Tunnel (`cloudflared`)**:
   - Create a Tunnel in Cloudflare Zero Trust and add a Public Hostname (e.g., `terminal.example.com`) pointing to `http://127.0.0.1:13000` (match your custom `LIMPET_PORT` if changed).
   - WebSocket upgrades are supported out of the box.
2. **Protect with Cloudflare Access**:
   - Create a **Self-hosted** application in **Access → Applications** for the same hostname, add an **Allow** policy restricted to your own email/identity provider, and tune **Session Duration** (e.g., `24h`+) for comfortable mobile reuse.
3. **Verify gating before starting production**:
   ```sh
   curl -sI https://<your-domain>/api/term   # Expect HTTP 302 redirecting to *.cloudflareaccess.com
   ```
4. **Mobile PWA behind Access (optional Bypass)**:
   - `web/index.html` already includes `crossorigin="use-credentials"` on the manifest link so logged-in browsers send `CF_Authorization` cookies.
   - If an Android browser's background WebAPK packager still fails to fetch icons without cookies, add a narrow Access **Bypass** policy (Everyone) covering **only these 4 static paths** (no API or session data is exposed):
     - `/manifest.json`, `/limpet.svg`, `/limpet-192.png`, `/limpet-512.png`

---

## Local terminals

Use `hc ls`, `hc run --bg /bin/sh` and `hc attach t1` (replace `t1` with the actual ID). The installer removes the retired `~/.local/bin/limpet` symlink only when it points to the installed server.

---

## Documentation

- [简体中文 README](./README.md)
- [AI Agent Guide (English)](./README.AGENT.md)
- [Deployment Notes (中文)](./deploy/README.md)

## License

[MIT](./LICENSE)
