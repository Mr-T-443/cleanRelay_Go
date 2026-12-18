import { useMemo, useState } from 'react';
import {
  Activity,
  Clock,
  Copy,
  Globe,
  Laptop,
  Network,
  RefreshCw,
  Search,
  Shield,
  Sparkles,
  Wifi,
} from 'lucide-react';
import { apiRequest, copyToClipboard, formatBytes, formatCount, formatRelativeTime } from '../lib/api';
import type { ClientRecord, DashboardState } from '../types/api';

interface ClientsViewProps {
  state: DashboardState;
  onNotify: (msg: string, tone?: 'info' | 'ok' | 'error') => void;
  onRefresh: () => void;
}

function ingressTone(ingress?: string): { bg: string; fg: string; border: string } {
  switch (ingress) {
    case 'Localhost':
    case 'Stdio':
      return { bg: 'rgba(34,197,94,0.14)', fg: '#4ade80', border: 'rgba(34,197,94,0.35)' };
    case 'Direct LAN':
    case 'Tailscale Tailnet':
      return { bg: 'rgba(56,189,248,0.14)', fg: '#38bdf8', border: 'rgba(56,189,248,0.35)' };
    case 'Tailscale Funnel':
    case 'Cloudflare Tunnel':
      return { bg: 'rgba(168,85,247,0.16)', fg: '#c084fc', border: 'rgba(168,85,247,0.38)' };
    default:
      return { bg: 'rgba(245,158,11,0.14)', fg: '#fbbf24', border: 'rgba(245,158,11,0.35)' };
  }
}

function isRecentlyActive(iso: string): boolean {
  const ts = Date.parse(iso);
  if (Number.isNaN(ts)) return false;
  return Date.now() - ts < 5 * 60 * 1000;
}

export function ClientsView({ state, onNotify, onRefresh }: ClientsViewProps) {
  const [query, setQuery] = useState('');
  const [ingressFilter, setIngressFilter] = useState('all');
  const [refreshingDNS, setRefreshingDNS] = useState(false);

  const clients = state.clients ?? [];

  const ingressOptions = useMemo(() => {
    const s = new Set<string>();
    for (const c of clients) {
      if (c.ingress) s.add(c.ingress);
    }
    return Array.from(s).sort();
  }, [clients]);

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase();
    return clients.filter((c) => {
      if (ingressFilter !== 'all' && (c.ingress || '') !== ingressFilter) return false;
      if (!q) return true;
      const hay = [
        c.id,
        c.name, c.service ?? "",
        c.version,
        c.remote,
        c.peer_addr ?? '',
        c.hostname ?? '',
        c.ingress ?? '',
        c.transport,
        c.protocol,
        c.user_agent ?? '',
        c.origin ?? '',
        c.tailscale_user ?? '',
        (c.capabilities ?? []).join(' '),
      ]
        .join(' ')
        .toLowerCase();
      return hay.includes(q);
    });
  }, [clients, ingressFilter, query]);

  const summary = useMemo(() => {
    let active5m = 0;
    let totalReqs = 0;
    let totalCalls = 0;
    let totalErrs = 0;
    let totalIO = 0;
    for (const c of clients) {
      if (isRecentlyActive(c.last_seen)) active5m++;
      totalReqs += c.requests ?? 0;
      totalCalls += c.tool_calls ?? 0;
      totalErrs += c.errors ?? 0;
      totalIO += (c.total_req_bytes ?? 0) + (c.total_resp_bytes ?? 0);
    }
    return { active5m, totalReqs, totalCalls, totalErrs, totalIO };
  }, [clients]);

  async function refreshDNS() {
    setRefreshingDNS(true);
    try {
      const res = await apiRequest<{ queued: number }>('/api/clients/refresh-dns', {});
      onNotify(`Queued reverse DNS lookup for ${res.queued} IP(s)`, 'ok');
      window.setTimeout(onRefresh, 600);
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'DNS refresh failed', 'error');
    } finally {
      setRefreshingDNS(false);
    }
  }

  async function handleCopy(label: string, value: string) {
    const ok = await copyToClipboard(value);
    onNotify(ok ? `${label} copied` : 'Clipboard unavailable', ok ? 'ok' : 'error');
  }

  function renderClientCard(c: ClientRecord) {
    const active = isRecentlyActive(c.last_seen);
    const tone = ingressTone(c.ingress);
    const totalIO = (c.total_req_bytes ?? 0) + (c.total_resp_bytes ?? 0);
    const calls = c.tool_calls ?? 0;
    const errs = c.errors ?? 0;
    const errPct = calls > 0 ? ((errs / calls) * 100).toFixed(1) : '0.0';

    return (
      <article
        key={c.id}
        className="rounded-xl border p-4 transition-colors"
        style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
      >
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="min-w-0 flex-1">
            <div className="flex flex-wrap items-center gap-2">
              <span
                className={`h-2.5 w-2.5 shrink-0 rounded-full ${active ? 'bg-emerald-400' : 'bg-slate-500'}`}
                title={active ? 'Active within last 5 minutes' : 'Idle'}
              />
              <h3 className="text-sm font-semibold tracking-tight">
                {[...new Set([c.service, c.name].filter(Boolean))].join(' · ') || 'Anonymous MCP Client'}
                {c.version && (
                  <span className="ml-1.5 font-mono-code text-xs font-normal" style={{ color: 'var(--text-muted)' }}>
                    v{c.version}
                  </span>
                )}
              </h3>
              <span
                className="rounded-full border px-2 py-0.5 text-[10px] font-bold uppercase tracking-wide"
                style={{ backgroundColor: tone.bg, color: tone.fg, borderColor: tone.border }}
              >
                {c.ingress || 'Direct'}
              </span>
              <span
                className="rounded-md border px-2 py-0.5 font-mono-code text-[11px]"
                style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)', color: 'var(--text-secondary)' }}
              >
                {c.transport}
              </span>
              {c.protocol && (
                <span
                  className="rounded-md px-1.5 py-0.5 font-mono-code text-[10px]"
                  style={{ backgroundColor: 'var(--bg-input)', color: 'var(--text-muted)' }}
                >
                  MCP {c.protocol}
                </span>
              )}
              {c.country && (
                <span className="rounded bg-indigo-500/15 px-1.5 py-0.5 font-mono-code text-[10px] font-semibold text-indigo-300">
                  {c.country}
                </span>
              )}
            </div>

            <div className="mt-1.5 flex flex-wrap items-center gap-x-3 gap-y-1 font-mono-code text-xs" style={{ color: 'var(--text-muted)' }}>
              <button
                type="button"
                onClick={() => void handleCopy('Session ID', c.id)}
                className="inline-flex items-center gap-1 hover:text-sky-400 cursor-pointer"
                title="Click to copy full session ID"
              >
                <span>ID: {c.id.length > 28 ? `${c.id.slice(0, 28)}…` : c.id}</span>
                <Copy className="h-3 w-3" />
              </button>
              <span className="inline-flex items-center gap-1">
                <Clock className="h-3 w-3" /> First {formatRelativeTime(c.first_seen)} · Last {formatRelativeTime(c.last_seen)}
              </span>
            </div>
          </div>

          <div className="grid grid-cols-4 gap-2 text-right font-mono-code text-xs tabular-nums">
            <div className="rounded-lg border px-2.5 py-1.5" style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}>
              <div className="text-[10px] uppercase" style={{ color: 'var(--text-muted)' }}>Reqs</div>
              <div className="font-semibold">{formatCount(c.requests)}</div>
            </div>
            <div className="rounded-lg border px-2.5 py-1.5" style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}>
              <div className="text-[10px] uppercase" style={{ color: 'var(--text-muted)' }}>Tools</div>
              <div className="font-semibold text-sky-400">{formatCount(calls)}</div>
            </div>
            <div className="rounded-lg border px-2.5 py-1.5" style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}>
              <div className="text-[10px] uppercase" style={{ color: 'var(--text-muted)' }}>Avg</div>
              <div className="font-semibold">{c.avg_latency_ms ?? 0}ms</div>
            </div>
            <div className="rounded-lg border px-2.5 py-1.5" style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}>
              <div className="text-[10px] uppercase" style={{ color: 'var(--text-muted)' }}>Errors</div>
              <div className="font-semibold" style={{ color: errs > 0 ? 'var(--danger)' : 'var(--ok)' }}>
                {errs} <span className="text-[10px] font-normal">({errPct}%)</span>
              </div>
            </div>
          </div>
        </div>

        <div
          className="mt-3 grid grid-cols-1 gap-3 rounded-lg border p-3 text-xs md:grid-cols-3"
          style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
        >
          <div className="space-y-1">
            <div className="flex items-center gap-1.5 text-[10px] font-semibold uppercase tracking-wider" style={{ color: 'var(--text-muted)' }}>
              <Globe className="h-3 w-3 text-sky-400" /> Network &amp; DNS
            </div>
            <div className="flex items-center gap-1.5 font-mono-code">
              <span className="font-semibold">{c.remote || '—'}</span>
              {c.remote && (
                <button
                  type="button"
                  onClick={() => void handleCopy('Client IP', c.remote)}
                  className="text-slate-400 hover:text-sky-400 cursor-pointer"
                  aria-label="Copy IP"
                >
                  <Copy className="h-3 w-3" />
                </button>
              )}
            </div>
            <div className="font-mono-code text-[11px]" style={{ color: 'var(--text-secondary)' }}>
              {c.hostname ? (
                <span>rDNS: <strong className="text-emerald-400">{c.hostname}</strong></span>
              ) : c.dns_status === 'pending' ? (
                <span className="text-amber-300">rDNS: resolving…</span>
              ) : (
                <span style={{ color: 'var(--text-muted)' }}>rDNS: no PTR record</span>
              )}
            </div>
            {c.peer_addr && c.peer_addr !== c.remote && (
              <div className="font-mono-code text-[11px]" style={{ color: 'var(--text-muted)' }}>
                Proxy peer: {c.peer_addr}
              </div>
            )}
            {c.tailscale_user && (
              <div className="font-mono-code text-[11px] text-sky-400">
                Tailscale: {c.tailscale_user}
              </div>
            )}
          </div>

          <div className="space-y-1">
            <div className="flex items-center gap-1.5 text-[10px] font-semibold uppercase tracking-wider" style={{ color: 'var(--text-muted)' }}>
              <Laptop className="h-3 w-3 text-purple-400" /> Client Metadata
            </div>
            <div className="truncate font-mono-code text-[11px]" title={c.user_agent || 'Not sent'} style={{ color: 'var(--text-secondary)' }}>
              UA: {c.user_agent || '—'}
            </div>
            <div className="truncate font-mono-code text-[11px]" title={c.origin || 'None'} style={{ color: 'var(--text-muted)' }}>
              Origin: {c.origin || '—'}
            </div>
            <div className="font-mono-code text-[11px]" style={{ color: 'var(--text-muted)' }}>
              Payload I/O: <strong style={{ color: 'var(--text-secondary)' }}>{formatBytes(totalIO)}</strong>
              {totalIO > 0 && ` (${formatBytes(c.total_req_bytes ?? 0)} in / ${formatBytes(c.total_resp_bytes ?? 0)} out)`}
            </div>
          </div>

          <div className="space-y-1.5">
            <div className="flex items-center gap-1.5 text-[10px] font-semibold uppercase tracking-wider" style={{ color: 'var(--text-muted)' }}>
              <Sparkles className="h-3 w-3 text-amber-400" /> Capabilities &amp; Activity
            </div>
            <div className="flex flex-wrap gap-1">
              {(c.capabilities ?? []).length > 0 ? (
                c.capabilities!.map((cap) => (
                  <span
                    key={cap}
                    className="rounded border px-1.5 py-0.5 font-mono-code text-[10px]"
                    style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)', color: 'var(--accent)' }}
                  >
                    {cap}
                  </span>
                ))
              ) : (
                <span className="text-[11px]" style={{ color: 'var(--text-muted)' }}>
                  Standard tool client (no extra capabilities declared)
                </span>
              )}
            </div>
            <div className="font-mono-code text-[11px]" style={{ color: 'var(--text-muted)' }}>
              Last RPC: <span style={{ color: 'var(--text-secondary)' }}>{c.last_method || '—'}</span>
              {c.last_tool && (
                <>
                  {' · Tool: '}
                  <span className="text-sky-400">{c.last_tool}</span>
                </>
              )}
            </div>
          </div>
        </div>
      </article>
    );
  }

  return (
    <div className="space-y-5">
      <div className="grid grid-cols-2 gap-3 lg:grid-cols-4">
        <div className="rounded-xl border p-4" style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}>
          <div className="flex items-center justify-between text-[11px] font-semibold uppercase tracking-wider" style={{ color: 'var(--text-muted)' }}>
            <span>Connected Clients</span>
            <Network className="h-4 w-4 text-sky-400" />
          </div>
          <div className="mt-1.5 text-2xl font-bold tabular-nums">{clients.length}</div>
          <div className="mt-0.5 text-xs" style={{ color: 'var(--text-secondary)' }}>
            {summary.active5m} active in last 5m · {state.sessions} session(s)
          </div>
        </div>

        <div className="rounded-xl border p-4" style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}>
          <div className="flex items-center justify-between text-[11px] font-semibold uppercase tracking-wider" style={{ color: 'var(--text-muted)' }}>
            <span>Client Requests</span>
            <Activity className="h-4 w-4 text-emerald-400" />
          </div>
          <div className="mt-1.5 text-2xl font-bold tabular-nums">{formatCount(summary.totalReqs)}</div>
          <div className="mt-0.5 text-xs" style={{ color: 'var(--text-secondary)' }}>
            {formatCount(summary.totalCalls)} tool calls · {summary.totalErrs} errors
          </div>
        </div>

        <div className="rounded-xl border p-4" style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}>
          <div className="flex items-center justify-between text-[11px] font-semibold uppercase tracking-wider" style={{ color: 'var(--text-muted)' }}>
            <span>Payload Volume</span>
            <Wifi className="h-4 w-4 text-purple-400" />
          </div>
          <div className="mt-1.5 text-2xl font-bold tabular-nums">{formatBytes(summary.totalIO)}</div>
          <div className="mt-0.5 text-xs" style={{ color: 'var(--text-secondary)' }}>
            {state.connection_modes.sse_subscribers} live dashboard tab(s)
          </div>
        </div>

        <div className="rounded-xl border p-4" style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}>
          <div className="flex items-center justify-between text-[11px] font-semibold uppercase tracking-wider" style={{ color: 'var(--text-muted)' }}>
            <span>Ingress Security</span>
            <Shield className="h-4 w-4 text-amber-400" />
          </div>
          <div className="mt-1.5 text-base font-bold">
            {state.connection_modes.lan_enabled ? 'LAN + Tailnet' : 'Loopback Only'}
          </div>
          <div className="mt-0.5 text-xs" style={{ color: 'var(--text-secondary)' }}>
            WebUI 404 stealth over public tunnels
          </div>
        </div>
      </div>

      <section
        className="flex flex-wrap items-center justify-between gap-2.5 rounded-xl border p-3.5"
        style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
      >
        <div className="flex min-w-[240px] flex-1 flex-wrap items-center gap-2">
          <div className="relative min-w-[220px] flex-1">
            <Search className="pointer-events-none absolute top-2.5 left-3 h-3.5 w-3.5" style={{ color: 'var(--text-muted)' }} />
            <input
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder="Filter by client name, IP, hostname, User-Agent, capability..."
              className="w-full rounded-lg border py-1.5 pr-3 pl-8 text-xs"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
            />
          </div>

          <select
            value={ingressFilter}
            onChange={(e) => setIngressFilter(e.target.value)}
            className="rounded-lg border px-2.5 py-1.5 text-xs"
            style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
          >
            <option value="all">All Ingress ({clients.length})</option>
            {ingressOptions.map((ing) => (
              <option key={ing} value={ing}>
                {ing}
              </option>
            ))}
          </select>
        </div>

        <button
          type="button"
          disabled={refreshingDNS || clients.length === 0}
          onClick={() => void refreshDNS()}
          className="flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium hover:opacity-85 disabled:opacity-40 cursor-pointer"
          style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-strong)' }}
        >
          <RefreshCw className={`h-3.5 w-3.5 ${refreshingDNS ? 'animate-spin' : ''}`} />
          {refreshingDNS ? 'Resolving DNS...' : 'Refresh Hostnames (rDNS)'}
        </button>
      </section>

      {filtered.length === 0 ? (
        <section
          className="rounded-xl border border-dashed p-10 text-center"
          style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
        >
          <Network className="mx-auto mb-2.5 h-8 w-8" style={{ color: 'var(--text-muted)' }} />
          <div className="text-sm font-medium">
            {clients.length === 0 ? 'No MCP clients have connected yet' : 'No clients match your current filter'}
          </div>
          <p className="mt-1 text-xs" style={{ color: 'var(--text-muted)' }}>
            {clients.length === 0
              ? 'Copy the MCP URL from the top bar and connect Gemini, Claude, ChatGPT, or an IDE client to see live session telemetry and rDNS diagnostics here.'
              : 'Clear the search box or ingress filter to view all connected clients.'}
          </p>
        </section>
      ) : (
        <div className="space-y-3">{filtered.map(renderClientCard)}</div>
      )}
    </div>
  );
}
