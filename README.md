# cleanRelay_Go

**Single-binary Go MCP server, multi-device SSH relay, SQLite FTS5 history store, and real-time embedded WebUI.**

`cleanRelay_Go` builds upon `web2pc` v3.0.1 and brings full architectural parity with `cleanRelay` — combining a minimalist, security-first Go engine (`CGO_ENABLED=0` static binary), **7 orthogonal MCP tools** with unified `target` routing (`local` or any SSH profile), persistent SQLite WAL + FTS5 execution history, split-horizon Cloudflare Tunnel / Tailscale Funnel / LAN networking, live `xterm.js` + `uPlot` embedded TypeScript WebUI, and a reusable transport-agnostic core (`internal/engine`) embeddable in future CLI or GUI AI harnesses.

---

## Core Capabilities

- **7 Orthogonal MCP Tools (Deterministic Alphabetical Order for Prompt-Cache Stability):**
  - `batch` — Dependency-aware DAG executor (`steps[]` with `depends_on`, Kahn cycle detection, `fail_fast`, bounded concurrency) across mixed `local` + SSH targets.
  - `exec` — One-shot `cmd`, concurrent `cmds[]`, persistent interactive PTYs (`start`, `send`, `read`, `resize`, `signal`, `list`, `kill`, `kill_elevated`), ANSI stripping for LLM reads, and explicit opt-in `elevated` (`sudo -n`).
  - `history` — Persistent SQLite WAL + FTS5 query tool (`sessions`, `recent`, `search`, `read`, `stats`) with automatic secret redaction.
  - `manage` — `mkdir`, `mv`, `cp`, `rm`, argv-safe `git`, workspace `pwd`/`cd`, `devices` (lists `local` + all SSH profiles), `status`, and `ack` (explicitly acknowledges live user guidance messages) across `local` or any SSH target.
  - `read` — File/line-slice reads, concurrent `paths[]`, directory listings/trees, metadata + SHA-256, unified `diff_with`, or SSRF-safe `https://` fetch across `local` or SSH targets (SFTP + SSH fallback).
  - `search` — Parallel grep/regex content search and filename search on `local` or SSH targets.
  - `write` — Atomic full writes, `append`, line patches, snippet `old`/`new` or `edits[]`, `dry_run` diffs, and concurrent `files[]` with deadlock-free per-path locks locally and atomic SFTP temp+rename (with base64-over-SSH fallback) remotely.
- **Security & Split-Horizon Networking:**
  - Constant-time token verification (`Authorization: Bearer`, `x-cleanrelay-token`, `x-web2pc-token`, `/mcp/<tok>`), atomic `0600` persistence, and live rotation (`POST /api/token/rotate`).
  - Automatic longest-first secret redaction across logs, audit trails, SSE streams, SQLite history, and tool outputs.
  - Symlink-safe path guard with optional `folder_jail` and `protect_data_dir` (blocks reads and writes inside `~/.cleanrelay`).
  - Strict split-horizon boundary: tunnel traffic (`CF-Connecting-IP`, `CF-Ray`, `Tailscale-Funnel-Request`, etc.) is limited to `/mcp*`, `/.well-known/*`, and `/oauth/*`; WebUI, `/api/*`, and `/ws/*` return `404` over tunnels.
  - Dual-stack IPv4/IPv6 listener, Cloudflare Quick/Named Tunnel supervisor, native Tailscale Funnel (`-public-url`, `-no-tunnel`), and OAuth 2.1 (DCR + PKCE).
- **Embedded TypeScript WebUI (`web/` → `internal/webui/dist`):**
  - React 19 + Tailwind CSS v4 + `xterm.js` + `uPlot` compiled into static assets and embedded via `//go:embed`.
  - **9 Views:** Overview, **Live Guidance** (non-interrupting user-to-AI steering queue with `pending` → `delivered` → `acknowledged` status), Approvals & Safety, MCP Activity, **History (FTS5)**, System & Cache, Clients & Terminal (with `^C`/`^D` signals, `Kill Elevated`, and live AI terminal attach), Diagnostic Logs, and Settings & SSH (with `allow_sudo`, `protect_data_dir`, live **Rotate Token**, **View INI**, and SSH profile CRUD/Test/Trust).
- **Complete Single-File INI Config:**
  - Every knob configurable via `config.ini` (`[server]`, `[limits]`, `[security]`, `[mcp]`, `[instructions]`, `[history]`, `[terminal]`, `[tunnel]`, `[logging]`, `[safety]`, `[ssh.<name>]`).
  - Precedence: `CLI flags > CLEANRELAY_* env > config.ini > ~/.cleanrelay/config.json > defaults`.

---

## Quick Start

```bash
# Build static release binary (Go 1.24+ & Node.js 20+ required at build time only)
make release

# Validate or inspect effective configuration
./cleanrelay -check-config
./cleanrelay -dump-config

# Edit ~/.cleanrelay/config.ini in $VISUAL / $EDITOR
./cleanrelay conf

# Start in current workspace (Cloudflare Quick Tunnel + local WebUI)
./cleanrelay .

# Expose WebUI on LAN with IPv4+IPv6 + terminal QR banner (tunnel still blocks WebUI)
./cleanrelay -lan -port 9494 .

# Tailscale Funnel / reverse proxy mode (no cloudflared)
./cleanrelay -no-tunnel -public-url https://mybox.tailnet.ts.net -port 9494 .

# Stdio MCP transport (for local CLI/desktop clients)
./cleanrelay -stdio .
```

---

## CLI Flags

```text
cleanrelay [flags] [project_dir]
cleanrelay conf                 Open config.ini in $VISUAL / $EDITOR
cleanrelay version              Print version
cleanrelay help                 Show usage and flags

  -config string                Path to config.ini (or CLEANRELAY_CONFIG)
  -data-dir string              Data directory (default ~/.cleanrelay, or CLEANRELAY_DATA_DIR)
  -port int                     Listen port (0 = random unused port)
  -random-port                  Always pick a random unused port
  -bind string                  Explicit bind IP/host (default: dual-stack IPv4+IPv6)
  -lan                          Expose WebUI on LAN over IPv4+IPv6 (tunnel still blocks WebUI)
  -public-url string            Explicit public HTTPS base URL (Tailscale Funnel / reverse proxy)
  -no-tunnel                    Disable Cloudflare Tunnel
  -cf-token string              Cloudflare Named Tunnel token (or CLEANRELAY_CF_TOKEN)
  -cf-bin string                Custom cloudflared binary path
  -mode string                  yolo (default) | permission | readonly
  -jail                         Restrict file tools inside project_dir
  -allow-sudo                   Explicit opt-in: allow non-interactive sudo execution
  -token string                 Override MCP bearer token (or CLEANRELAY_TOKEN)
  -rotate-token                 Generate and persist a new MCP bearer token
  -stdio                        Also serve MCP over stdin/stdout
  -dump-config                  Print effective active configuration as INI and exit
  -check-config                 Validate config.ini and exit
  -no-open                      Do not auto-open browser on startup
  -no-qr                        Suppress terminal QR box
  -quiet                        Suppress stderr logs and banner
  -version                      Print version and exit
```

---

## Build, Test, Audit & Profiling

```bash
make web          # Typecheck & bundle React/TS WebUI into internal/webui/dist
make release      # Build static CGO_ENABLED=0 binary (./cleanrelay)
make native       # CPU-tuned static build (GOAMD64=v3 / GOARM64)
make pgo          # Collect merged CPU profile into cmd/cleanrelay/default.pgo
make pgo-release  # Build static binary with Go Profile-Guided Optimization (-pgo)
make cross-build  # Parallel build of 12 OS/arch targets into dist/
make test         # Run go test -race -v ./...
make fuzz         # Run native Go fuzz tests (INI, path jail, FTS5, shell quoting)
make bench        # Run all package benchmarks with -benchmem
make stress       # Run end-to-end concurrent HTTP/MCP/WebUI load & leak tester (cmd/cr-bench)
make profile      # Capture pprof CPU/memory profiles in profiles/ and print top hotspots
make audit        # Run lizard (CC <= 10), go vet ./..., and tsc --noEmit
make install      # Install ./cleanrelay into ~/.local/bin
```

## License

MIT — see [LICENSE](LICENSE).
