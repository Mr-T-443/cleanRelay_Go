# cleanRelay_Go

**Single-binary Go MCP server, multi-device SSH relay, append-only JSONL history store, and real-time embedded WebUI.**

`cleanRelay_Go` builds upon `web2pc` v3.0.1 and brings full architectural parity with `cleanRelay` — combining a minimalist, security-first Go engine (`CGO_ENABLED=0` static binary with zero SQLite/CGo bloat), **7 orthogonal MCP tools** with unified `target` routing (`local` or any SSH profile), persistent append-only rotated JSONL execution history, split-horizon Cloudflare Tunnel / Tailscale Funnel / LAN networking, live `xterm.js` + `uPlot` embedded TypeScript WebUI, and a reusable transport-agnostic core (`internal/engine`) embeddable in future CLI or GUI AI harnesses.

---

## Core Capabilities

- **7 Orthogonal MCP Tools (Deterministic Alphabetical Order for Prompt-Cache Stability):**
  - `batch` — Dependency-aware DAG executor (`steps[]` with `depends_on`, Kahn cycle detection, `fail_fast`, bounded concurrency) with 1-line structured JSON `BatchSummary` headers across mixed `local` + SSH targets.
  - `exec` — One-shot `cmd`, concurrent `cmds[]`, explicit opt-in `elevated` (`sudo -n`), ad-hoc or saved-profile SSH execution, and unified active-command inspection & cancellation (`action="list" | "cancel" | "kill" | "kill_elevated"`) across local, elevated, batch, and remote executions.
  - `history` — Persistent append-only JSONL query tool (`sessions`, `recent`, `search`, `read`, `inbox`, `stats`) with daily/16 MiB segment rotation, startup crash-safe tail recovery, retention/entry pruning, regex/case-sensitive search, O(log N) indexed entry reads, `rg`/`grep`-friendly segment files, and automatic secret + ad-hoc SSH password redaction.
  - `manage` — `mkdir`, `mv`, `cp`, `rm`, argv-safe read-only `git`, workspace `pwd`/`cd`, SFTP `push`/`pull`, `devices` (lists `local` + all SSH profiles), `status`, and `ack` (explicitly acknowledges live user guidance messages) across `local` or any SSH target.
  - `read` — File/line-slice reads, concurrent `paths[]`, directory listings/trees, metadata + SHA-256, unified `diff_with`, or SSRF-safe `https://` fetch across `local` or SSH targets (SFTP + SSH fallback, opt-in per-profile TTL caching).
  - `search` — Parallel zero-regex literal fast path or regex content search and filename search on `local` or SSH targets.
  - `write` — Atomic full writes, `append`, line patches, snippet `old`/`new` or `edits[]` (with nearest-line fuzzy `ERR_EDIT_MISMATCH` hints), compact JSON `WriteAck` by default (`dry_run`/`diff` for full unified diffs), and concurrent `files[]` with deadlock-free per-path locks locally and atomic SFTP temp+rename remotely.
- **Structured AI Ergonomics & Direct Reads:**
  - Unified JSON `ToolError` envelope across 12 stable error codes (`ERR_INVALID_ARGS`, `ERR_NOT_FOUND`, `ERR_JAIL_VIOLATION`, `ERR_SAFETY_BLOCKED`, `ERR_READONLY_MODE`, `ERR_PERMISSION_DENIED`, `ERR_APPROVAL_TIMEOUT`, `ERR_EDIT_MISMATCH`, `ERR_CMD_TIMEOUT`, `ERR_SSH_CONNECTION`, `ERR_USER_CONTROL`, `ERR_INTERNAL`) with `retryable`, `hint`, and `details`.
  - Local and SSH reads and searches query the requested target directly. The file watcher, background workspace indexing, cache settings, cache endpoints and refresh tool argument have been removed. Remove the retired -cache-mb flag from launch commands. Older INI settings are ignored.
- **High-Throughput & Low-Resource Runtime (PC, Edge & Android):**
  - Pooled-buffer JSON-RPC 2.0 `tools/call` fast path with transparent `go-sdk` fallback, pooled 256 KiB sliding-window JSONL search with whole-window pre-check, true in-place circular terminal ring buffers, lock-free atomic secret redaction, and SIMD-assisted case-insensitive search.
  - Battery- and mobile-friendly idle behavior: zero background telemetry timer wakeups when no WebUI dashboard tab is connected, and automatic hardware/OS-scaled soft `GOMEMLIMIT` (`64–128 MiB` on Android / ≤2 GiB RAM, `256–512 MiB` on desktop/server; overridable via `GOMEMLIMIT`).
- **Security & Split-Horizon Networking:**
  - Constant-time token verification (`Authorization: Bearer`, `x-cleanrelay-token`, `x-web2pc-token`, `/mcp/<tok>`), atomic `0600` persistence, and live rotation (`POST /api/token/rotate`).
  - Automatic longest-first secret redaction across logs, audit trails, SSE streams, SQLite history, terminal transcripts, and tool outputs.
  - Symlink-safe path guard with optional `folder_jail` and `protect_data_dir` (blocks reads and writes inside `~/.cleanrelay`).
  - Strict split-horizon boundary: tunnel traffic (`CF-Connecting-IP`, `CF-Ray`, `Tailscale-Funnel-Request`, etc.) is limited to `/mcp*`, `/.well-known/*`, and `/oauth/*`; WebUI, `/api/*`, `/ws/*`, and `/debug/pprof/*` return `404` over tunnels.
  - Dual-stack IPv4/IPv6 listener, Cloudflare Quick/Named Tunnel supervisor, native Tailscale Funnel (`-public-url`, `-no-tunnel`), and OAuth 2.1 (DCR + PKCE).
- **Embedded TypeScript WebUI (`web/` → `internal/webui/dist`):**
  - React 19 + Tailwind CSS v4 + `xterm.js` + `uPlot` compiled into static assets and embedded via `//go:embed`, synced via payload-carrying delta SSE events, 80ms burst micro-batching, and conditional `/api/state?since_ver=` (`304 Not Modified`).
  - **10 Views:** **Overview** (KPIs, execution mode, active command cancellation, multi-endpoint copy panel, compact connected clients summary, live `uPlot` charts), **MCP Clients** (ingress classification, IP + async rDNS hostnames, negotiated capabilities, User-Agent/Origin, live per-client call/error/latency/IO metrics), **Terminal** (full-screen multi-tab human `xterm.js` PTY + SSH terminal with persistent mounted tabs, rename/clear/font-size/signal/respawn), **Live Guidance**, **Approvals & Safety** (live countdown timers + session auto-approval rules), **MCP Activity** (Expand All / Collapse All, active command cancellation, syntax highlighting), **History** (redesigned JSONL search with regex/case toggles, master-detail inspector, JSONL export), **System**, **Diagnostic Logs**, and tabbed **Settings & SSH** (fleet SSH diagnostics + host-key pinning).
- **Modern CLI & Single-File INI Config:**
  - TTY, terminal-width, and `NO_COLOR`-aware side-by-side startup banner + half-block QR, single-line colorized runtime activity logs, masked tokens in logs, shutdown summary, `cleanrelay doctor`, and grouped `--help`.
  - Every knob configurable via `config.ini` (`[server]`, `[limits]`, `[security]`, `[mcp]`, `[instructions]`, `[history]`, `[terminal]`, `[tunnel]`, `[logging]`, `[safety]`, `[ssh.<name>]`).
  - Precedence: `CLI flags > CLEANRELAY_* env > config.ini > ~/.cleanrelay/config.json > defaults`.

---

## Quick Start

```bash
# Build static release binary (Go 1.27.1+ and Node.js 22.18+ for development, Python 3.11+ for upgrade tests)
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

## Activity and guidance

Use Ctrl+K or Cmd+K to jump to any section. Open **MCP Activity** and expand a call for a color-coded Hjson preview with inline Bash highlighting. **Command** shows a decoded Bash command when a single `cmd` is available. **Raw** shows the recorded request and response, subject to redaction. Preview formatting never changes the executed request. Oversized, clipped, or unsupported previews fall back to the recorded text.

All seven tools accept optional `task_id`, `model_id`, `from`, and `descrip` strings in arguments or request `_meta`. For example, a client can send

```json
{"name":"read","arguments":{"path":"README.md","task_id":"inspect-readme","from":"Codex","descrip":"Check the documented startup flags."}}
```

Tool results include the four fields in `result._meta`. The relay generates missing task names and descriptions and uses `unknown` for undisclosed model IDs or unresolved clients. Some clients hide response metadata or cache their tool schemas. Reconnect after upgrading.

For **Live Guidance**, choose a service to deliver once on the next matching successful response across IPs. Choose an individual endpoint to narrow delivery. Stateless OAuth clients share a connection label across IPs for each registration. Without an explicit session or OAuth registration the fallback is transport and IP. A service, registration, or IP can cover several conversations. These labels are routing hints. Keep sensitive data out of guidance.

Dashboard errors count tool errors and timeouts. Policy blocks and denials have separate counters. A command returning a nonzero shell exit status can still be a successful execution of the MCP tool.

## Restart controls

**Overview → Connections → Restart services** offers an authenticated CleanRelay restart for fixed-port Linux HTTP processes with /proc mounted. Stdio, random ports, and startup token rotation disable it. Restart re-executes the current process image with its original arguments, disconnecting active tools and terminals. Use the service manager to deploy a replacement binary.

A running Cloudflare tunnel restarts with the relay. Quick Tunnel URLs can change. A configured `.ts.net` public URL enables Tailscale controls. **Restart Both** restarts tailscaled first and then the relay. This requires existing noninteractive systemd permission for tailscaled.service and can interrupt other tailnet connections. No privileges are granted automatically.

## CLI Flags

```text
cleanrelay [flags] [project_dir]
cleanrelay conf                 Open config.ini in $VISUAL / $EDITOR
cleanrelay doctor               Verify config, history DB, binaries, port & SSH profiles
cleanrelay version              Print version
cleanrelay help                 Show grouped usage and flags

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
make pgo-native   # Build CPU-tuned (GOAMD64=v3 / GOARM64) static binary with PGO
make perf-check   # Run audit + bench + stress regression gate
make cross-build  # Parallel build of 12 OS/arch targets into dist/
make test         # Run go test -race -v ./...
make fuzz         # Run native Go fuzz tests (INI, path jail, FTS5, shell quoting)
make bench        # Run all package benchmarks with -benchmem
make bench-save   # Run 3-iteration package benchmarks and save to profiles/bench-latest.txt
make stress       # Run end-to-end concurrent HTTP/MCP/WebUI load & leak tester (cmd/cr-bench)
make stress-lowmem # Run constrained stress test (GOMAXPROCS=2, GOMEMLIMIT=96MiB)
make perf-stat    # Run cr-bench under Linux perf stat hardware counters
make profile      # Capture pprof CPU/memory profiles in profiles/ and print top hotspots
make audit        # Run lizard (CC <= 10), go vet ./..., and tsc --noEmit
make install      # Install ./cleanrelay into ~/.local/bin
```

## License

MIT — see [LICENSE](LICENSE).

## Measuring MCP activity

Use the same Go toolchain, assets, history setting and CPU count for both builds. Keep profiles local. The synthetic HTTP benchmark creates a temporary workspace and runs eleven scenarios. The fixed-state test seeds the same 400 reads before measuring dashboard requests.

```sh
make web
make test
make audit
go test ./internal/mcpserver -run '^$' -bench 'MCP|Attributed' -benchmem -benchtime=500ms -count=5
go test ./cmd/cr-bench -run '^$' -bench FixedState -benchmem -benchtime=2s -count=5
go run ./cmd/cr-bench -workers 4 -duration 800ms -history=true
go test ./internal/mcpserver -run '^$' -bench Attributed -benchtime=3s -cpuprofile=cpu.out -memprofile=heap.out
go tool pprof -top -cum cpu.out
```

## Detached Linux upgrades

The optional `scripts/relay_upgrade.py` targets a user-owned `~/.local/bin/cleanrelay`, system unit `cleanrelay.service`, `Restart=always`, and a loopback admin dashboard on port 9494. It requires Python 3.11+, pidfds, and a separate running user systemd manager. Back up configuration first. Provide a verified native binary, its expected SHA-256 and the installed SHA-256. The preflight checks both hashes, the running image and dashboard health.

```sh
python3 scripts/relay_upgrade.py "$candidate" "$new_sha" "$old_sha" --check
systemd-run --user --on-active=30s --timer-property=AccuracySec=1s \
  --unit=cleanrelay-upgrade /usr/bin/python3 "$PWD/scripts/relay_upgrade.py" "$candidate" "$new_sha" "$old_sha"
journalctl --user -u cleanrelay-upgrade.service
```

The second command arms a real replacement. The script retains the old image alongside the executable, swaps atomically and signals only the verified process. Systemd starts the new image. Two consecutive health checks must pass for that PID. Failed startup triggers restoration of the previous image. Configuration and tunnel settings stay in place. Active sessions may disconnect. A local health check cannot verify an external tunnel.

[Direct-read migration and performance results](docs/direct-reads.md)
