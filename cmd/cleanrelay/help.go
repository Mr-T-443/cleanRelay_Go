package main

import (
	"fmt"
	"os"

	"cleanrelay/internal/mcpserver"
)

func printHelp() {
	fmt.Fprintf(os.Stderr, `cleanRelay_Go v%s — Single-Binary MCP Bridge, SSH Relay & Embedded WebUI

Usage:
  cleanrelay [flags] [project_dir]
  cleanrelay conf                 Open config.ini in $VISUAL / $EDITOR
  cleanrelay doctor               Verify config, history DB, binaries, port & SSH profiles
  cleanrelay version              Print version and exit
  cleanrelay help                 Show this grouped help message

Server & Network:
  -port int                       Listen port (0 = random unused port)
  -random-port                    Always pick a random unused port (overrides config.ini)
  -bind string                    Explicit bind IP/host (default: dual-stack IPv4+IPv6)
  -lan                            Expose WebUI on whole LAN over IPv4+IPv6 (tunnels still 404 WebUI)
  -hostname string                Override auto-detected LAN hostname
  -ipv4-only / -ipv6-only         Restrict listener to IPv4 or IPv6 only
  -stdio                          Also serve MCP over stdin/stdout
  -no-open                        Do not auto-open dashboard in browser on startup
  -no-qr / -qr-url string         Suppress QR box or select target (auto|hostname|ipv4|ipv6|local)

Tunnel & Public Access:
  -no-tunnel                      Disable Cloudflare Tunnel (local/LAN only)
  -cf-token string                Cloudflare Named Tunnel token [env: CLEANRELAY_CF_TOKEN]
  -cf-bin string                  Custom path to cloudflared binary [env: CLEANRELAY_CF_BIN]
  -public-url string              Explicit HTTPS base URL (Tailscale Funnel / reverse proxy) [env: CLEANRELAY_PUBLIC_URL]

Security & Execution:
  -mode string                    Execution mode: yolo (default), permission, or readonly
  -jail                           Restrict file tools inside project_dir
  -allow-sudo                     Explicit opt-in: allow non-interactive sudo execution
  -token string                   Override MCP bearer token [env: CLEANRELAY_TOKEN]
  -rotate-token                   Generate, persist, and activate a new MCP token

Workspace & Performance:
  -config string                  Path to config.ini [env: CLEANRELAY_CONFIG]
  -data-dir string                Data directory (default ~/.cleanrelay) [env: CLEANRELAY_DATA_DIR]
  -cache-mb int                   Workspace LRU cache memory cap in MB (default 64)
  -max-concurrency int            Max parallel worker pool size (default 8, range 1-64)
  -system-instructions-file path  Load persistent AI instructions from file
  -system-instructions text       Inline persistent AI instructions text

Diagnostics & Logging:
  -log-level string               Log threshold: trace | debug | info | warn | error
  -log-json                       Emit newline-delimited JSON logs
  -log-file path                  Append full-timestamp logs to file
  -pprof                          Enable local-only /debug/pprof/* (stealth 404 over tunnels)
  -quiet                          Suppress stderr logs and startup banner
  -check-config / -dump-config    Validate config or print effective INI and exit
  -version                        Print version and exit

Examples:
  cleanrelay .                                    Start in cwd (Quick Tunnel + local WebUI)
  cleanrelay -lan -port 9494 .                    Expose WebUI on LAN with QR banner
  cleanrelay -no-tunnel -public-url https://h.ts.net -port 9494 .
  cleanrelay doctor                               Run local & SSH diagnostics
`, mcpserver.ServerVersion)
}
