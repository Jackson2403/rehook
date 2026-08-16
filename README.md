# ReHook

> A fast, local-first webhook catcher and replay TUI. Skip the SaaS, keep your data local.

Stop fighting third-party webhook dashboards. Catch, inspect, and replay webhooks straight from your terminal.

[![Go Version](https://img.shields.io/badge/go-1.25+-00ADD8?style=flat&logo=go)](https://golang.org)
[![License](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

## Why ReHook?

Third-party webhook dashboards are slow, proprietary, and hoard your data. ReHook is a
local-first, open-source alternative that gives you a temporary public URL, catches every
incoming request, saves it to a local SQLite database, and lets you inspect and replay it —
all from a beautiful terminal UI.

- **Rebellion against paid SaaS** — no account, no dashboard, no lock-in.
- **Terminal aesthetics** — a syntax-highlighted, keyboard-driven TUI.
- **Massive time-saver** — replay any webhook to `localhost` in one keypress.

## Features (MVP)

- **Temporary public URL** generated via **Cloudflare Quick Tunnels** (`cloudflared`) or **localtunnel**.
- **Local HTTP server** catches payloads on that URL.
- **SQLite persistence** at `~/.rehook/data.db` — captured requests (headers, body, timestamp) are stored locally; bodies are truncated above 5 MiB.
- **Two-pane TUI**: scrollable list of webhooks (status, time, source) + JSON/highlighted payload.
- **Replay engine**: press `r` to forward the captured request to `localhost:8080` and inspect the response.

## Install

```sh
# From source
go install github.com/Jackson2403/rehook@latest
```

Or prebuilt binaries from [Releases](https://github.com/Jackson2403/rehook/releases).

Requires [Go 1.25 or newer](https://go.dev/dl/). `cloudflared` tunnel mode additionally needs the
[cloudflared binary](https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/downloads/);
`localtunnel` (default) needs no external tool.

## Usage

```sh
# Default: localtunnel, listen on 8080, replay to http://localhost:8080
rehook

# Cloudflare Quick Tunnel
rehook --tunnel cloudflared

# Custom ports
rehook --port 9090 --replay-target http://localhost:3000

# Custom database location
rehook --db ~/custom/rehook.db
```

```
┌───────────────────────┬────────────────────────────────────────────┐
│  Incoming Webhooks    │    POST /stripe/webhook                   │
│                       │    Status 200 · 12:04:33 · stripe.com      │
│  > 200 12:04:33   POST│                                             │
│    200 12:04:30   POST│  { "id": "evt_1",                          │
│    201 12:03:59   POST│    "type": "checkout.session.completed"    │
│                       │  }                                         │
│                       │                                             │
└───────────────────────┴────────────────────────────────────────────┘
  j/k select · r replay · q quit
```

## How it works

1. ReHook starts a local HTTP server on `--port` (default `8080`).
2. It opens a tunnel (`localtunnel` by default, or `--tunnel cloudflared`), which wraps that
   port in a temporary public URL.
3. Incoming requests are captured, persisted to SQLite (`~/.rehook/data.db`), and pushed live
   into the TUI.
4. Press `r` on any captured webhook to replay it (method, path, body, and non-hop-by-hop headers)
   to `--replay-target` (default `http://localhost:8080`) and view the response.

## Keyboard Controls

| Key | Action |
|-----|--------|
| `j` / `k` | Move down / up the list |
| `r` | Replay selected request to your local server |
| `?` | Toggle help |
| `q` / `Ctrl+C` | Quit |

## Security

- **Captured payloads may contain secrets.** Webhooks often carry authorization
  headers, cookies, signatures, or PII. ReHook stores them locally in plaintext SQLite
  (`~/.rehook/data.db`) with no encryption. Use it on machines you trust, and treat the
  database file as sensitive.
- **The public URL is unauthenticated.** Anyone who discovers the temporary URL can send
  requests to your local server. That is the point of the tool, but the printed URL should
  be treated as public while a session is running.
- **The catch server binds to loopback.** Incoming traffic is only relayed to your local
  server over `127.0.0.1`; the raw catch endpoint is not exposed to your LAN.
- **Replay makes outbound requests.** Pressing `r` sends an HTTP request to
  `--replay-target` (default `http://localhost:8080`). Only point this at a development
  server you control.

## Roadmap

- [ ] Editing requests before replay
- [ ] Search / filter by source
- [ ] Export to JSON / curl command
- [x] Response inspection for replay

## License

[MIT](LICENSE)
