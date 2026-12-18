import {
  Activity,
  ArrowRight,
  Copy,
  ExternalLink,
  Network,
  RefreshCw,
  ShieldAlert,
  Square,
} from 'lucide-react';
import { MetricChart } from '../components/MetricChart';
import {
  apiRequest,
  formatBytes,
  formatCount,
  formatDuration,
  formatRate,
  formatRelativeTime,
} from '../lib/api';
import type { DashboardState, NavTab, PermissionMode } from '../types/api';

interface OverviewViewProps {
  state: DashboardState;
  theme: 'dark' | 'light';
  onNotify: (msg: string, tone?: 'info' | 'ok' | 'error') => void;
  onRefresh: () => void;
  onNavigate: (tab: NavTab) => void;
  onCopyUrl: (url: string, label?: string) => void;
}

const MODES: Array<{ id: PermissionMode; title: string; desc: string; accent: string }> = [
  {
    id: 'yolo',
    title: 'YOLO (Direct)',
    desc: 'Immediate execution for files, commands, and SSH. Safety guardrails stay enforced.',
    accent: '#ef4444',
  },
  {
    id: 'permission',
    title: 'Permission Queue',
    desc: 'Reads run immediately; writes, git mutations, and commands pause for WebUI approval.',
    accent: '#f59e0b',
  },
  {
    id: 'readonly',
    title: 'Read-Only',
    desc: 'Inspection and search only. All mutating filesystem and shell actions are blocked.',
    accent: '#38bdf8',
  },
];

const AI_CONNECTORS = [
  { name: 'Gemini Apps', href: 'https://gemini.google.com/apps' },
  { name: 'Claude', href: 'https://claude.ai/settings/connectors' },
  { name: 'ChatGPT', href: 'https://chatgpt.com/#settings/Connectors' },
];

export function OverviewView({
  state,
  theme,
  onNotify,
  onRefresh,
  onNavigate,
  onCopyUrl,
}: OverviewViewProps) {
  const ts = state.timeseries.map((p) => p.ts);
  const cpuSeries = state.timeseries.map((p) => p.cpu_pct);
  const memSeries = state.timeseries.map((p) => p.mem_pct);
  const rxSeries = state.timeseries.map((p) => p.net_rx_kbps);
  const txSeries = state.timeseries.map((p) => p.net_tx_kbps);
  const callsSeries = state.timeseries.map((p) => p.calls_delta);
  const latSeries = state.timeseries.map((p) => p.avg_ms);
  const heapSeries = state.timeseries.map((p) => p.heap_mb);
  const goSeries = state.timeseries.map((p) => p.goroutines);

  const activeExecs = state.active_execs ?? [];
  const primaryURL = state.mcp_url || state.connection_modes.local_mcp_url;

  async function switchMode(mode: PermissionMode) {
    try {
      await apiRequest('/api/mode', { mode });
      onNotify(`Execution mode switched to ${mode}`, 'ok');
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Mode update failed', 'error');
    }
  }

  async function restart(relay: boolean, network: boolean) {
    const target = [relay && 'CleanRelay', network && state.restart_tunnel].filter(Boolean).join(' + ');
    const warning = network && state.restart_tunnel === 'Tailscale'
      ? 'All Tailscale connections on this host may briefly disconnect.'
      : state.restart_tunnel === 'Cloudflare Quick Tunnel' ? 'The public URL may change.' : '';
    if (!window.confirm(`Restart ${target}? ${relay ? 'Active tools and terminals may disconnect.' : ''} ${warning}`)) return;
    try {
      await apiRequest(relay ? '/api/service/restart' + (network ? '?tunnel=1' : '') : '/api/tunnel/restart', {});
      onNotify(`Restart requested for ${target}`, 'info');
      if (relay) {
        for (let n = 0; n < 30; n++) {
          await new Promise(resolve => setTimeout(resolve, 1000));
          try {
            const res = await fetch('/', { cache: 'no-store', signal: AbortSignal.timeout(2000) });
            if (res.ok) { window.location.reload(); return; }
          } catch { /* Listener still restarting. */ }
        }
        onNotify('Relay has not reconnected. Check service logs.', 'error');
      } else onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Restart failed', 'error');
    }
  }

  async function cancelExec(id?: string) {
    try {
      const res = await apiRequest<{ cancelled: number }>('/api/execs/cancel', id ? { id } : {});
      onNotify(`Cancelled ${res.cancelled} running command(s)`, 'info');
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Cancel failed', 'error');
    }
  }

  const kpis = [
    {
      label: 'Service Uptime',
      value: formatDuration(state.stats.uptime_sec),
      sub: `Host ${formatDuration(state.host_info.uptime_sec)}`,
      tone: 'var(--ok)',
    },
    {
      label: 'MCP Calls',
      value: formatCount(state.stats.total_calls),
      sub: `Avg ${state.stats.avg_latency_ms} ms`,
      tone: 'var(--accent)',
    },
    {
      label: 'Error Rate',
      value: `${state.stats.error_rate_pct}%`,
      sub: `${state.stats.total_errors} errors · ${state.stats.total_blocked} blocked · ${state.stats.total_denied} denied`,
      tone: state.stats.error_rate_pct > 5 ? 'var(--danger)' : 'var(--ok)',
    },
    {
      label: 'MCP Clients',
      value: String(state.clients.length),
      sub: `${state.sessions} session(s) · ${state.connection_modes.sse_subscribers} UI`,
      tone: 'var(--info)',
    },
    {
      label: 'Cache Hit Rate',
      value: `${state.cache.hit_rate}%`,
      sub: `${state.cache.files} files · ${formatBytes(state.cache.bytes_used)}`,
      tone: 'var(--ok)',
    },
    {
      label: 'History (JSONL)',
      value: formatCount(state.history_stats?.total_entries ?? 0),
      sub: `${formatBytes(state.history_stats?.db_bytes ?? 0)} · ${state.history_stats?.segment_files ?? 0} seg`,
      tone: 'var(--accent)',
    },
  ];

  const endpoints: Array<{ label: string; url: string; tag: string }> = [];
  if (state.mcp_url) {
    endpoints.push({ label: 'Public MCP Endpoint', url: state.mcp_url, tag: 'HTTPS' });
  }
  if (state.connection_modes.local_mcp_url) {
    endpoints.push({ label: 'Local Loopback MCP', url: state.connection_modes.local_mcp_url, tag: 'Local' });
  }
  if (state.connection_modes.lan_enabled && state.connection_modes.lan_url) {
    endpoints.push({ label: 'LAN WebUI', url: state.connection_modes.lan_url, tag: 'LAN' });
  }

  return (
    <div className="space-y-5">
      {state.pending.length > 0 && (
        <div
          className="flex flex-wrap items-center justify-between gap-3 rounded-xl border px-4 py-3"
          style={{ backgroundColor: 'rgba(245,158,11,0.12)', borderColor: 'rgba(245,158,11,0.45)' }}
        >
          <div className="flex items-center gap-2.5 text-sm font-medium text-amber-300">
            <ShieldAlert className="h-5 w-5 shrink-0" />
            <span>{state.pending.length} mutating MCP request(s) awaiting your approval.</span>
          </div>
          <button
            type="button"
            onClick={() => onNavigate('approvals')}
            className="rounded-lg bg-amber-500 px-3 py-1.5 text-xs font-bold text-slate-950 hover:bg-amber-400 cursor-pointer"
          >
            Review Queue
          </button>
        </div>
      )}

      {activeExecs.length > 0 && (
        <div
          className="rounded-xl border px-4 py-3"
          style={{ backgroundColor: 'rgba(56,189,248,0.08)', borderColor: 'rgba(56,189,248,0.35)' }}
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-2 text-xs font-semibold text-sky-300">
              <Activity className="h-4 w-4 animate-pulse" />
              <span>{activeExecs.length} In-Flight MCP Command(s)</span>
            </div>
            <button
              type="button"
              onClick={() => void cancelExec()}
              className="flex items-center gap-1 rounded-lg border border-red-500/40 bg-red-500/15 px-2.5 py-1 text-xs font-semibold text-red-300 hover:bg-red-500/25 cursor-pointer"
            >
              <Square className="h-3 w-3" /> Cancel All
            </button>
          </div>
          <div className="mt-2 space-y-1.5">
            {activeExecs.slice(0, 4).map((ex) => (
              <div
                key={ex.id}
                className="flex items-center justify-between gap-2 rounded-lg border px-2.5 py-1.5 font-mono-code text-xs"
                style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
              >
                <div className="flex min-w-0 items-center gap-2">
                  <span className="rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-300">{ex.target}</span>
                  {ex.elevated && (
                    <span className="rounded bg-amber-500/20 px-1.5 py-0.5 text-[10px] font-bold text-amber-300">SUDO</span>
                  )}
                  <span className="truncate">{ex.command}</span>
                </div>
                <button
                  type="button"
                  onClick={() => void cancelExec(ex.id)}
                  className="shrink-0 rounded border border-red-500/40 px-2 py-0.5 text-[11px] text-red-300 hover:bg-red-500/20 cursor-pointer"
                >
                  Cancel
                </button>
              </div>
            ))}
          </div>
        </div>
      )}

      <div className="grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-6">
        {kpis.map((kpi) => (
          <div
            key={kpi.label}
            className="rounded-xl border p-4 transition-colors"
            style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
          >
            <div className="flex items-center justify-between gap-1">
              <span className="text-[11px] font-semibold uppercase tracking-wider" style={{ color: 'var(--text-muted)' }}>
                {kpi.label}
              </span>
              <span className="h-2 w-2 rounded-full" style={{ backgroundColor: kpi.tone }} />
            </div>
            <div className="mt-1.5 text-xl font-bold tracking-tight tabular-nums">{kpi.value}</div>
            <div className="mt-0.5 truncate text-[11px]" style={{ color: 'var(--text-secondary)' }}>
              {kpi.sub}
            </div>
          </div>
        ))}
      </div>

      <div className="grid grid-cols-1 gap-4 xl:grid-cols-3">
        <section
          className="rounded-xl border p-4 xl:col-span-2"
          style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
        >
          <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
            <h2 className="text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
              Execution &amp; Permission Mode
            </h2>
            <span className="text-xs" style={{ color: 'var(--text-muted)' }}>
              Jail: <strong>{state.settings.folder_jail ? 'On' : 'Off'}</strong> · Safety:{' '}
              <strong>{state.settings.safety.enabled ? 'Active' : 'Paused'}</strong> · Workers:{' '}
              <strong>{state.settings.max_concurrency}</strong>
            </span>
          </div>
          <div className="grid grid-cols-1 gap-3 md:grid-cols-3">
            {MODES.map((m) => {
              const active = state.settings.mode === m.id;
              return (
                <button
                  key={m.id}
                  type="button"
                  onClick={() => void switchMode(m.id)}
                  className="rounded-xl border-2 p-3.5 text-left transition cursor-pointer"
                  style={{
                    backgroundColor: active ? `${m.accent}18` : 'var(--bg-elevated)',
                    borderColor: active ? m.accent : 'var(--border-subtle)',
                  }}
                >
                  <div className="flex items-center justify-between gap-2">
                    <span className="text-sm font-semibold">{m.title}</span>
                    {active && (
                      <span
                        className="h-2 w-2 rounded-full"
                        style={{ backgroundColor: m.accent }}
                      />
                    )}
                  </div>
                  <div className="mt-1 text-xs leading-relaxed" style={{ color: 'var(--text-secondary)' }}>
                    {m.desc}
                  </div>
                </button>
              );
            })}
          </div>
        </section>

        <section
          className="flex flex-col justify-between rounded-xl border p-4"
          style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
        >
          <div>
            <div className="mb-3 flex items-center justify-between gap-2">
              <h2 className="flex items-center gap-1.5 text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
                <Network className="h-3.5 w-3.5 text-sky-400" /> Connected Clients ({state.clients.length})
              </h2>
              <button
                type="button"
                onClick={() => onNavigate('clients')}
                className="flex items-center gap-1 text-xs font-medium text-sky-400 hover:underline cursor-pointer"
              >
                Inspect <ArrowRight className="h-3 w-3" />
              </button>
            </div>

            {state.clients.length === 0 ? (
              <div
                className="rounded-lg border border-dashed px-3 py-6 text-center text-xs"
                style={{ borderColor: 'var(--border-subtle)', color: 'var(--text-muted)' }}
              >
                No MCP clients connected yet.
              </div>
            ) : (
              <div className="space-y-2">
                {state.clients.slice(0, 3).map((c) => (
                  <div
                    key={c.id}
                    className="flex items-center justify-between gap-2 rounded-lg border px-2.5 py-2 text-xs"
                    style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
                  >
                    <div className="min-w-0">
                      <div className="truncate font-semibold">
                        {c.service || c.name || 'MCP Client'}
                        {c.version ? ` v${c.version}` : ''}
                      </div>
                      <div className="truncate font-mono-code text-[11px]" style={{ color: 'var(--text-muted)' }}>
                        {c.hostname || c.remote} · {c.ingress || c.transport}
                      </div>
                    </div>
                    <div className="shrink-0 text-right font-mono-code text-[11px] tabular-nums">
                      <div className="font-semibold text-sky-400">{formatCount(c.tool_calls ?? c.requests)}</div>
                      <div style={{ color: 'var(--text-muted)' }}>{formatRelativeTime(c.last_seen)}</div>
                    </div>
                  </div>
                ))}
              </div>
            )}
          </div>

          <div className="mt-3 flex items-center justify-between border-t pt-2.5 text-[11px]" style={{ borderColor: 'var(--border-subtle)', color: 'var(--text-muted)' }}>
            <span>Payload: {formatBytes(state.stats.total_req_bytes + state.stats.total_resp_bytes)}</span>
            <span>{state.settings.ssh_profiles?.length ?? 0} SSH profile(s)</span>
          </div>
        </section>
      </div>

      <section
        className="rounded-xl border p-4"
        style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
      >
        <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
          <div>
            <h2 className="text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
              MCP Endpoints &amp; AI Connectors
            </h2>
            <div className="mt-0.5 text-xs" style={{ color: 'var(--text-muted)' }}>
              Port <span className="font-mono-code">{state.connection_modes.port}</span>
              {state.connection_modes.dual_stack ? ' (IPv4+IPv6)' : ''}
              {' · '}Tunnel: <strong>{state.restart_tunnel || state.tunnel.status}</strong>
              {state.connection_modes.stdio_enabled ? ' · Stdio Active' : ''}
            </div>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            {AI_CONNECTORS.map((c) => (
              <button
                key={c.name}
                type="button"
                onClick={() => {
                  onCopyUrl(primaryURL, 'MCP URL');
                  window.open(c.href, '_blank', 'noopener,noreferrer');
                }}
                className="flex items-center gap-1.5 rounded-lg border px-2.5 py-1.5 text-xs font-medium hover:opacity-85 cursor-pointer"
                style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-strong)' }}
              >
                {c.name} <ExternalLink className="h-3 w-3" />
              </button>
            ))}
            {[
              { label: 'CleanRelay', relay: true, network: false, visible: state.restart_available },
              { label: state.restart_tunnel, relay: false, network: true, visible: state.restart_tunnel },
              { label: 'Both', relay: true, network: true, visible: state.restart_available && state.restart_tunnel === 'Tailscale' },
            ].filter(item => item.visible).map(item => (
              <button key={item.label} type="button"
                onClick={() => void restart(item.relay, item.network)}
                className="flex items-center gap-1.5 rounded-lg border px-2.5 py-1.5 text-xs font-medium hover:opacity-85 cursor-pointer"
                style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-strong)' }}
              >
                <RefreshCw className="h-3.5 w-3.5" /> Restart {item.label}
              </button>
            ))}
          </div>
        </div>

        <div className="space-y-2">
          {endpoints.map((ep) => (
            <div key={ep.label} className="flex flex-wrap items-center gap-2">
              <span
                className="w-36 shrink-0 text-xs font-medium"
                style={{ color: 'var(--text-secondary)' }}
              >
                {ep.label}
              </span>
              <input
                readOnly
                value={ep.url}
                onFocus={(e) => e.currentTarget.select()}
                className="font-mono-code min-w-[240px] flex-1 rounded-lg border px-3 py-1.5 text-xs"
                style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
              />
              <button
                type="button"
                onClick={() => onCopyUrl(ep.url, ep.label)}
                className="flex items-center gap-1 rounded-lg border px-2.5 py-1.5 text-xs font-medium hover:opacity-85 cursor-pointer"
                style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-strong)' }}
              >
                <Copy className="h-3.5 w-3.5" /> Copy
              </button>
            </div>
          ))}
        </div>

        {state.tunnel.error && (
          <div className="mt-2.5 rounded-lg border border-red-500/30 bg-red-500/10 px-3 py-2 text-xs text-red-300">
            Tunnel diagnostic: {state.tunnel.error}
          </div>
        )}
      </section>

      <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
        <MetricChart
          title="Host CPU & Memory"
          subtitle={`CPU ${state.host_info.cpu_pct}% · RAM ${state.host_info.mem_pct}%`}
          timestamps={ts}
          seriesData={[cpuSeries, memSeries]}
          seriesConfig={[
            { label: 'CPU', stroke: '#38bdf8', fill: 'rgba(56,189,248,0.14)', unit: '%' },
            { label: 'Memory', stroke: '#a855f7', fill: 'rgba(168,85,247,0.12)', unit: '%' },
          ]}
          yRange={[0, 100]}
          theme={theme}
        />
        <MetricChart
          title="Network Throughput"
          subtitle={`RX ${formatRate(state.host_info.net_rx_kbps)} · TX ${formatRate(state.host_info.net_tx_kbps)}`}
          timestamps={ts}
          seriesData={[rxSeries, txSeries]}
          seriesConfig={[
            { label: 'RX', stroke: '#22c55e', fill: 'rgba(34,197,94,0.12)', unit: ' KB/s' },
            { label: 'TX', stroke: '#f59e0b', fill: 'rgba(245,158,11,0.12)', unit: ' KB/s' },
          ]}
          theme={theme}
        />
        <MetricChart
          title="MCP Throughput & Latency"
          subtitle={`${formatCount(state.stats.total_calls)} total · ${state.stats.avg_latency_ms} ms avg`}
          timestamps={ts}
          seriesData={[callsSeries, latSeries]}
          seriesConfig={[
            { label: 'Calls / 2s', stroke: '#38bdf8', unit: '' },
            { label: 'Avg ms', stroke: '#fb7185', unit: ' ms' },
          ]}
          theme={theme}
        />
        <MetricChart
          title="Go Runtime Heap & Goroutines"
          subtitle={`Heap ${state.runtime.heap_alloc_mb} MB · ${state.runtime.goroutines} goroutines`}
          timestamps={ts}
          seriesData={[heapSeries, goSeries]}
          seriesConfig={[
            { label: 'Heap', stroke: '#34d399', fill: 'rgba(52,211,153,0.12)', unit: ' MB' },
            { label: 'Goroutines', stroke: '#818cf8', unit: '' },
          ]}
          theme={theme}
        />
      </div>
    </div>
  );
}
