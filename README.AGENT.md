# Limpet — AI Agent Guide (Deployment & Operations)

Human README: [English](./README.en.md) | [简体中文](./README.md) | Deployment Notes (zh-CN): [deploy/README.md](./deploy/README.md)

This document is written specifically for AI coding/ops agents helping a user **build, deploy, integrate, operate, or troubleshoot Limpet**. Follow every safety boundary below strictly.

---

## 1. Architecture

`limpet-server` serves HTTP and WebSocket traffic and embeds Vue and xterm.js with `-tags limpet_embed`. Run `limpet-server version` for the build version. A separate local `herdr-core` owns terminal processes. SQLite stores settings, workspace order and local display names. The data directory contains `server.lock`, `limpet.db` and `uploads/`.

## 2. Critical Safety Rules for Agents

1. **Separate dev vs production state**: Always export `LIMPET_HOME=~/.limpet-dev` (or a temporary path) for dev servers and tests. **Never** start a test server against `~/.limpet` while production is running.
2. **Isolate terminals**. Set `LIMPET_HERDR_SOCKET` to the development core socket. Changing the data directory alone leaves the gateway connected to the default core.
3. **Stop only the intended gateway**. Use plain `kill <pid>` for the development server or the systemd user unit for production. Do not kill a process tree.
4. **External auth required**: Limpet has **no built-in authentication**. Never bind `LIMPET_ADDR` to `0.0.0.0` or expose a port externally unless protected by Cloudflare Access, Tailscale, or an authenticating reverse proxy.
5. **Confirm before deploying production**: Running [`deploy/install.sh`](./deploy/install.sh) immediately builds, replaces `/opt/limpet/limpet-server`, and starts `limpet-server.service` (reaching external traffic if a tunnel is active). Ask the user before running it in production environments.

---

## 3. Prerequisites & Preflight Checks

Run these checks before building or deploying:

```sh
# Toolchain & runtimes
command -v go node pnpm hc

hc --version
systemctl --user show-environment >/dev/null # production only
```

Use a running local `herdr-core` (tested with 0.1.23). See [isolated browser tests](./tests/README.md).

## 4. Build & Deployment Playbooks

### Playbook A — Local development

```sh
: "${LIMPET_HERDR_SOCKET:?Set the development core socket}"
export LIMPET_HERDR_SOCKET LIMPET_HOME="$HOME/.limpet-dev"
mkdir -p "$LIMPET_HOME"
pnpm --dir web install --frozen-lockfile
pnpm --dir web build
CGO_ENABLED=0 go build -tags limpet_embed -o "$LIMPET_HOME/limpet-server" ./server
"$LIMPET_HOME/limpet-server"
```

Check `http://127.0.0.1:4040/api/term` in a separate terminal.

### Playbook B — Production Install & Upgrades (`systemd --user`)

Production installs to `/opt/limpet` (default) and runs independent of the Git working tree:

1. **One-time install directory setup**:
   ```sh
   sudo mkdir -p /opt/limpet && sudo chown "$USER": /opt/limpet
   ```
2. **Ensure WSL/systemd user persistence** (needed for auto-start and survival across shell exits):
   ```sh
   loginctl enable-linger "$USER"
   ```
3. **Run installer / upgrader** (from repo root, inside a normal user shell so `PATH` captures Windows tools on WSL2 if desired):
   ```sh
   ./deploy/install.sh
   ```
   What [`deploy/install.sh`](./deploy/install.sh) does:
   - Builds `web/` (`pnpm build`);
   - Builds `CGO_ENABLED=0 go build -tags limpet_embed -ldflags "-X main.version=$version"` atomically to `/opt/limpet/limpet-server`;
   - Removes the retired `~/.local/bin/limpet` symlink only if it targets the installed server. Use `hc` locally.
   - Writes `~/.config/systemd/user/limpet-server.service` with `LIMPET_ADDR=127.0.0.1:${LIMPET_PORT:-13000}`, `LANG=${LANG:-C.UTF-8}`, WSLg env vars, and a `PATH` snapshot;
   - Runs `systemctl --user daemon-reload`, enables and restarts `limpet-server.service`.

4. **Upgrade behavior**:
   - Existing core terminals survive gateway restarts.
   - Verify after deploy:
     ```sh
     /opt/limpet/limpet-server version
     systemctl --user is-active limpet-server.service
     curl -sSf http://127.0.0.1:13000/api/term
     ```

5. **Custom install path or port**:
   ```sh
   LIMPET_PORT=13001 ./deploy/install.sh /opt/custom-limpet
   ```

6. **Uninstall**:
   ```sh
   systemctl --user disable --now limpet-server
   rm -f ~/.config/systemd/user/limpet-server.service
   systemctl --user daemon-reload
   rm -rf /opt/limpet
   # ~/.limpet settings and uploads are preserved unless manually deleted
   ```

### Playbook C — Reverse Proxy / Cloudflare Tunnel + Cloudflare Access

Production defaults to `127.0.0.1:13000` (configurable via `LIMPET_PORT`). Point `cloudflared` or a reverse proxy to that loopback address (HTTP + WebSocket upgrade required on `/api/ws/*`):

- **Cloudflare Tunnel (`cloudflared`) ingress example**:
  ```yaml
  ingress:
    - hostname: terminal.example.com
      service: http://127.0.0.1:13000   # match LIMPET_PORT if customized
    - service: http_status:404
  ```
- **Cloudflare Access checklist**:
  1. Create a **Self-hosted** Access Application covering the public hostname, with an **Allow** policy restricted strictly to the owner's email/IdP.
  2. Set a practical **Session Duration** (e.g., `24h`+) so mobile browsers do not constantly interrupt active terminal tabs.
  3. Verify Access gates unauthenticated traffic **before** starting `limpet-server.service`:
     ```sh
     curl -sI https://<your-domain>/api/term   # expect HTTP 302 to *.cloudflareaccess.com
     ```
- **PWA behind Cloudflare Access**: `web/index.html` already includes `<link rel="manifest" href="/manifest.json" crossorigin="use-credentials" />` so logged-in browsers attach `CF_Authorization` cookies when fetching the manifest. If a specific Android browser's background WebAPK packager still fails to fetch icons without session cookies, instruct the user to add an unauthenticated Access **Bypass** policy strictly for these 4 static paths (contains zero API or session data):
  - `/manifest.json`, `/limpet.svg`, `/limpet-192.png`, `/limpet-512.png`

---

## 5. CLI & API Reference for Agents

### Local terminals

Use `hc ls`, `hc run --bg /bin/sh` and `hc attach <id>` on the intended core.

### Environment Variables

| Variable | Default | Purpose |
| --- | --- | --- |
| `LIMPET_HOME` | `~/.limpet` | Gateway lock, SQLite database and uploads |
| `LIMPET_ADDR` | `127.0.0.1:4040` (`127.0.0.1:13000` in `install.sh`) | HTTP/WebSocket bind address |
| `LIMPET_HERDR_SOCKET` | `${XDG_RUNTIME_DIR:-/run/user/<uid>}/herdr-core/default.sock` | Local core socket |
| `LIMPET_PORT` | `13000` | Port written into systemd unit by `deploy/install.sh` |

### HTTP / WebSocket Endpoints

All non-API paths fall back to SPA `index.html` (except existing static files in `web/dist`).

- `GET /api/term`: Returns JSON array `[{ id, name, created, attached, cwd?, cmd? }]` (`cwd` folds `$HOME` to `~`; `cmd` is basename-only).
- `POST /api/term` accepts a name, cwd and either a preset or a template with an optional task. Check `firstMessage.sent` before assuming delivery.
- `GET /api/templates` lists usable templates.
- `POST /api/term/{id}/rename` changes the local display name. `/seen` syncs a viewed turn and `/close` ends the terminal.
- `GET /api/ws/events` streams snapshots, status, backend availability and terminal endings.
- `GET /api/ws/term/{id}`: WebSocket stream.
  - Binary frames: raw terminal PTY output (server -> client) and input bytes (client -> server).
  - Text frames (JSON):
    - Server -> client: `ready` (with optional `cols`, `rows`), `live`, `fullWidth`, `size` (`cols`, `rows`), `ping`
    - Client -> server: `resize` (`cols`, `rows`; explicit `0, 0` enters Lock Width mode without changing remote PTY dimensions or claiming size ownership), `pong`

---

## 6. Daily Operations & Troubleshooting

| Task / Symptom | Command / Cause & Fix |
| --- | --- |
| Service status & logs | `systemctl --user status limpet-server` / `journalctl --user -u limpet-server -f` |
| HTTP 503 on terminal APIs | Check `hc server status` and the configured core socket. The gateway reconnects automatically. |
| Go tests | `LIMPET_HOME=~/.limpet-dev go test -race -count=1 ./server` |
