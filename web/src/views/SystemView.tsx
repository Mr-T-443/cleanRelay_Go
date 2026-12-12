import { useState } from 'react';
import { Activity, ChevronDown, ChevronRight, Cpu, HardDrive, Network, RefreshCw, Trash2 } from 'lucide-react';
import { CacheManagerPanel } from '../components/CacheManagerPanel';
import { apiRequest, formatBytes, formatCount, formatDuration, formatRate } from '../lib/api';
import type { DashboardState } from '../types/api';

interface SystemViewProps {
  state: DashboardState;
  onNotify: (msg: string, tone?: 'info' | 'ok' | 'error') => void;
  onRefresh: () => void;
}

function ProgressBar({ pct, color }: { pct: number; color: string }) {
  const clamped = Math.max(0, Math.min(100, pct));
  return (
    <div className="h-2.5 w-full overflow-hidden rounded-full" style={{ backgroundColor: 'var(--bg-input)' }}>
      <div className="h-full rounded-full transition-all" style={{ width: `${clamped}%`, backgroundColor: color }} />
    </div>
  );
}

export function SystemView({ state, onNotify, onRefresh }: SystemViewProps) {
  const [hotFilesOpen, setHotFilesOpen] = useState(false);
  const h = state.host_info;
  const rt = state.runtime;
  const c = state.cache;
  const cm = state.connection_modes;
  const cachePct = c.bytes_cap > 0 ? Math.round((c.bytes_used / c.bytes_cap) * 100) : 0;

  async function refreshCache() {
    try {
      await apiRequest('/api/cache/refresh', {});
      onNotify('Workspace cache & index refreshed', 'ok');
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Cache refresh failed', 'error');
    }
  }

  async function clearCache() {
    try {
      await apiRequest('/api/cache/clear', {});
      onNotify('Workspace cache cleared', 'ok');
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Cache clear failed', 'error');
    }
  }

  return (
    <div className="space-y-6">
      {/* Top KPI Strip */}
      <div className="grid grid-cols-2 gap-3.5 sm:grid-cols-4">
        <div className="rounded-xl border p-4" style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}>
          <div className="text-[11px] font-semibold uppercase tracking-wider" style={{ color: 'var(--text-muted)' }}>
            Host CPU
          </div>
          <div className="mt-1.5 text-2xl font-bold tabular-nums">{h.cpu_pct}%</div>
          <div className="mt-1 text-xs" style={{ color: 'var(--text-secondary)' }}>
            Load {h.load_1} / {h.load_5} / {h.load_15}
            {h.temp_c ? ` · ${h.temp_c}°C` : ''}
          </div>
        </div>
        <div className="rounded-xl border p-4" style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}>
          <div className="text-[11px] font-semibold uppercase tracking-wider" style={{ color: 'var(--text-muted)' }}>
            Host Memory
          </div>
          <div className="mt-1.5 text-2xl font-bold tabular-nums">{h.mem_pct}%</div>
          <div className="mt-1 text-xs tabular-nums" style={{ color: 'var(--text-secondary)' }}>
            {h.mem_used_mb} / {h.mem_total_mb} MB ({h.mem_avail_mb} avail)
          </div>
        </div>
        <div className="rounded-xl border p-4" style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}>
          <div className="text-[11px] font-semibold uppercase tracking-wider" style={{ color: 'var(--text-muted)' }}>
            Daemon Footprint
          </div>
          <div className="mt-1.5 text-2xl font-bold tabular-nums">{rt.rss_mb ?? rt.sys_mb} MB</div>
          <div className="mt-1 text-xs tabular-nums" style={{ color: 'var(--text-secondary)' }}>
            Heap {rt.heap_alloc_mb} MB · {rt.goroutines} goroutines
          </div>
        </div>
        <div className="rounded-xl border p-4" style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}>
          <div className="text-[11px] font-semibold uppercase tracking-wider" style={{ color: 'var(--text-muted)' }}>
            Workspace Cache
          </div>
          <div className="mt-1.5 text-2xl font-bold tabular-nums">{c.hit_rate}%</div>
          <div className="mt-1 text-xs tabular-nums" style={{ color: 'var(--text-secondary)' }}>
            {formatBytes(c.bytes_used)} / {formatBytes(c.bytes_cap)} · {c.files} files
          </div>
        </div>
      </div>

      {/* Host Machine & Real-Time Compute */}
      <section
        className="rounded-xl border p-5"
        style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
      >
        <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
          <h2 className="flex items-center gap-2 text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
            <Cpu className="h-4 w-4 text-sky-400" /> Host Machine &amp; Real-Time Compute
          </h2>
          <span className="font-mono-code text-xs tabular-nums" style={{ color: 'var(--text-muted)' }}>
            Uptime {formatDuration(h.uptime_sec)}
            {h.procs ? ` · ${h.procs} procs` : ''}
            {h.temp_c ? ` · ${h.temp_c}°C` : ''}
          </span>
        </div>

        <dl className="grid grid-cols-1 gap-4 text-xs sm:grid-cols-2 lg:grid-cols-4">
          <div className="rounded-lg border p-3" style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}>
            <dt style={{ color: 'var(--text-muted)' }}>Hostname</dt>
            <dd className="mt-1 font-mono-code text-sm font-semibold">{h.static.hostname || '—'}</dd>
          </div>
          <div className="rounded-lg border p-3" style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}>
            <dt style={{ color: 'var(--text-muted)' }}>OS / Distro</dt>
            <dd className="mt-1 text-sm font-medium">
              {h.static.platform ? `${h.static.platform} ${h.static.platform_version ?? ''}` : h.static.os}
            </dd>
          </div>
          <div className="rounded-lg border p-3" style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}>
            <dt style={{ color: 'var(--text-muted)' }}>Kernel &amp; Arch</dt>
            <dd className="mt-1 font-mono-code text-xs">
              {h.static.kernel || '—'} · {h.static.arch}
            </dd>
          </div>
          <div className="rounded-lg border p-3" style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}>
            <dt style={{ color: 'var(--text-muted)' }}>Processor</dt>
            <dd className="mt-1 truncate text-xs font-medium" title={h.static.cpu_model || h.static.arch}>
              {h.static.cpu_model || h.static.arch} ({h.static.cores}c / {h.static.threads}t)
            </dd>
          </div>
        </dl>

        <div className="mt-5 grid grid-cols-1 gap-5 lg:grid-cols-2">
          <div className="space-y-4">
            <div>
              <div className="mb-1.5 flex flex-wrap justify-between gap-2 text-xs">
                <span className="font-medium">
                  CPU Utilization
                  {(h.cpu_user_pct != null || h.cpu_system_pct != null) && (
                    <span className="ml-2 font-mono-code text-[11px]" style={{ color: 'var(--text-muted)' }}>
                      usr {h.cpu_user_pct ?? 0}% · sys {h.cpu_system_pct ?? 0}% · io {h.cpu_iowait_pct ?? 0}% · idle{' '}
                      {h.cpu_idle_pct ?? 0}%
                    </span>
                  )}
                </span>
                <span className="font-mono-code font-semibold tabular-nums">{h.cpu_pct}%</span>
              </div>
              <ProgressBar pct={h.cpu_pct} color="#38bdf8" />
            </div>

            {h.per_core_cpu && h.per_core_cpu.length > 0 && (
              <div className="grid grid-cols-2 gap-2.5 sm:grid-cols-4">
                {h.per_core_cpu.map((pct, i) => (
                  <div
                    key={i}
                    className="rounded-lg border px-3 py-2 text-xs"
                    style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
                  >
                    <div className="mb-1.5 flex justify-between font-mono-code tabular-nums">
                      <span style={{ color: 'var(--text-muted)' }}>Core {i}</span>
                      <span className="font-semibold">{pct}%</span>
                    </div>
                    <ProgressBar pct={pct} color={pct > 85 ? '#ef4444' : '#38bdf8'} />
                  </div>
                ))}
              </div>
            )}
          </div>

          <div className="space-y-4">
            <div>
              <div className="mb-1.5 flex flex-wrap justify-between gap-2 text-xs">
                <span className="font-medium">
                  RAM ({h.mem_used_mb} / {h.mem_total_mb} MB · {h.mem_avail_mb} MB avail
                  {h.mem_cached_mb ? ` · ${h.mem_cached_mb} cached` : ''})
                </span>
                <span className="font-mono-code font-semibold tabular-nums">{h.mem_pct}%</span>
              </div>
              <ProgressBar pct={h.mem_pct} color="#a855f7" />
            </div>

            {h.swap_total_mb > 0 && (
              <div>
                <div className="mb-1.5 flex justify-between text-xs">
                  <span className="font-medium">
                    Swap ({h.swap_used_mb} / {h.swap_total_mb} MB)
                  </span>
                  <span className="font-mono-code font-semibold tabular-nums">{h.swap_pct}%</span>
                </div>
                <ProgressBar pct={h.swap_pct} color="#f59e0b" />
              </div>
            )}

            <div
              className="grid grid-cols-3 gap-3 rounded-lg border p-3 font-mono-code text-xs tabular-nums"
              style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
            >
              <div>
                <div className="text-[11px]" style={{ color: 'var(--text-muted)' }}>Disk Read</div>
                <div className="mt-0.5 text-sm font-semibold text-emerald-400">{formatRate(h.disk_read_kbps ?? 0)}</div>
              </div>
              <div>
                <div className="text-[11px]" style={{ color: 'var(--text-muted)' }}>Disk Write</div>
                <div className="mt-0.5 text-sm font-semibold text-amber-400">{formatRate(h.disk_write_kbps ?? 0)}</div>
              </div>
              <div>
                <div className="text-[11px]" style={{ color: 'var(--text-muted)' }}>Disk IOPS</div>
                <div className="mt-0.5 text-sm font-semibold text-sky-400">{h.disk_iops ?? 0} /s</div>
              </div>
            </div>
          </div>
        </div>
      </section>

      {/* Go Runtime & Workspace Cache Summary */}
      <section
        className="rounded-xl border p-5"
        style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
      >
        <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
          <h2 className="flex items-center gap-2 text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
            <Activity className="h-4 w-4 text-emerald-400" /> Go Process Runtime &amp; Stat-Validated Cache
          </h2>
          <div className="flex gap-2">
            <button
              type="button"
              onClick={() => void refreshCache()}
              className="flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium hover:opacity-85 cursor-pointer"
              style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-strong)' }}
            >
              <RefreshCw className="h-3.5 w-3.5" /> Re-Index Cache
            </button>
            <button
              type="button"
              onClick={() => void clearCache()}
              className="flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium hover:opacity-85 cursor-pointer"
              style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
            >
              <Trash2 className="h-3.5 w-3.5" /> Clear Cache
            </button>
          </div>
        </div>

        <dl className="grid grid-cols-2 gap-3 text-xs sm:grid-cols-3 lg:grid-cols-5">
          <div className="rounded-lg border p-3" style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}>
            <dt style={{ color: 'var(--text-muted)' }}>Go Runtime / PID</dt>
            <dd className="mt-1 font-mono-code font-semibold">
              {rt.go_version} (#{rt.pid})
            </dd>
          </div>
          <div className="rounded-lg border p-3" style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}>
            <dt style={{ color: 'var(--text-muted)' }}>Process RSS / CPU</dt>
            <dd className="mt-1 font-mono-code font-semibold tabular-nums">
              {rt.rss_mb ?? rt.sys_mb} MB · {rt.process_cpu_pct ?? 0}%
            </dd>
          </div>
          <div className="rounded-lg border p-3" style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}>
            <dt style={{ color: 'var(--text-muted)' }}>Heap Alloc / Next GC</dt>
            <dd className="mt-1 font-mono-code font-semibold tabular-nums">
              {rt.heap_alloc_mb} / {rt.next_gc_mb ?? 0} MB
            </dd>
          </div>
          <div className="rounded-lg border p-3" style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}>
            <dt style={{ color: 'var(--text-muted)' }}>FDs / Threads / Goroutines</dt>
            <dd className="mt-1 font-mono-code font-semibold tabular-nums">
              {rt.open_fds ?? 0} / {rt.threads ?? 0} / {rt.goroutines}
            </dd>
          </div>
          <div className="rounded-lg border p-3" style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}>
            <dt style={{ color: 'var(--text-muted)' }}>GC / Hit Latency</dt>
            <dd className="mt-1 font-mono-code font-semibold tabular-nums">
              {rt.num_gc} GC ({rt.last_gc_pause_ms}ms) · {c.avg_hit_us}µs
            </dd>
          </div>
        </dl>

        <div
          className="mt-4 rounded-lg border p-4"
          style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
        >
          <div className="mb-2 flex flex-wrap justify-between gap-2 text-xs">
            <span className="font-medium">
              LRU Cache Occupancy ({formatBytes(c.bytes_used)} / {formatBytes(c.bytes_cap)} · {c.files} cached ·{' '}
              {c.indexed_files ?? 0} indexed · {c.watcher_active ? `${c.watched_dirs ?? 0} watched dirs` : 'watcher off'})
            </span>
            <span className="font-mono-code font-semibold tabular-nums">
              {c.hit_rate}% hit ({c.hits}/{c.hits + c.misses})
            </span>
          </div>
          <ProgressBar pct={cachePct} color="#22c55e" />
          <div className="mt-2 flex flex-wrap justify-between gap-2 font-mono-code text-[11px]" style={{ color: 'var(--text-muted)' }}>
            <span>
              Auto-inv: {c.auto_invalidations} · Stale-bypass: {c.stale_bypassed ?? 0} · Evictions: {c.evictions} · Miss avg: {c.avg_miss_us}µs
            </span>
            <span>{c.last_indexed_at ? `Last indexed ${c.last_indexed_at}` : 'Not yet indexed'}</span>
          </div>
        </div>

        {c.hot_files && c.hot_files.length > 0 && (
          <div className="mt-4">
            <button
              type="button"
              onClick={() => setHotFilesOpen((v) => !v)}
              className="flex items-center gap-1.5 text-xs font-semibold uppercase tracking-wider cursor-pointer"
              style={{ color: 'var(--text-secondary)' }}
            >
              {hotFilesOpen ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
              Hot Cached Files ({c.hot_files.length})
            </button>
            {hotFilesOpen && (
              <div
                className="mt-2 max-h-48 space-y-1.5 overflow-y-auto rounded-lg border p-3 text-xs"
                style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
              >
                {c.hot_files.map((f) => (
                  <div key={f.path} className="flex justify-between gap-3 font-mono-code">
                    <span className="truncate">{f.path}</span>
                    <span className="shrink-0 tabular-nums" style={{ color: 'var(--text-muted)' }}>
                      {f.hits} hits · {formatBytes(f.bytes)}
                    </span>
                  </div>
                ))}
              </div>
            )}
          </div>
        )}
      </section>

      <CacheManagerPanel state={state} onNotify={onNotify} />

      {/* Transports & Storage */}
      <div className="grid grid-cols-1 gap-5 lg:grid-cols-2">
        <section
          className="rounded-xl border p-5"
          style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
        >
          <h2 className="mb-3.5 flex items-center gap-2 text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
            <Network className="h-4 w-4 text-sky-400" /> Service Transports
          </h2>
          <dl className="grid grid-cols-1 gap-3 text-xs sm:grid-cols-2">
            <div className="rounded-lg border p-3" style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}>
              <dt style={{ color: 'var(--text-muted)' }}>Loopback Dashboard</dt>
              <dd className="mt-1 font-mono-code">{cm.loopback_url}</dd>
            </div>
            <div className="rounded-lg border p-3" style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}>
              <dt style={{ color: 'var(--text-muted)' }}>LAN / Tailnet Access</dt>
              <dd className="mt-1 font-mono-code">{cm.lan_enabled ? cm.lan_url || 'Enabled' : 'Loopback Only'}</dd>
            </div>
            <div className="rounded-lg border p-3" style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}>
              <dt style={{ color: 'var(--text-muted)' }}>Stdio MCP</dt>
              <dd className="mt-1 font-mono-code">{cm.stdio_enabled ? 'Active' : 'Disabled'}</dd>
            </div>
            <div className="rounded-lg border p-3" style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}>
              <dt style={{ color: 'var(--text-muted)' }}>Cloudflare Tunnel</dt>
              <dd className="mt-1 font-mono-code">
                {cm.tunnel_mode} · {cm.tunnel_status}
              </dd>
            </div>
          </dl>
        </section>

        <section
          className="rounded-xl border p-5"
          style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
        >
          <h2 className="mb-3.5 flex items-center gap-2 text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
            <HardDrive className="h-4 w-4 text-sky-400" /> Storage Volumes ({(h.disks ?? []).length})
          </h2>
          {(h.disks ?? []).length === 0 ? (
            <div className="text-sm" style={{ color: 'var(--text-muted)' }}>
              No physical volumes reported.
            </div>
          ) : (
            <div className="space-y-3">
              {(h.disks ?? []).map((d) => (
                <div
                  key={d.mount}
                  className="rounded-lg border p-3 text-xs"
                  style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
                >
                  <div className="flex items-center justify-between gap-2">
                    <span className="truncate font-mono-code font-semibold">{d.mount}</span>
                    <span
                      className="shrink-0 rounded px-1.5 py-0.5 text-[10px] font-semibold"
                      style={{ backgroundColor: 'var(--bg-input)', color: 'var(--text-secondary)' }}
                    >
                      {[d.fs_type, d.kind].filter(Boolean).join(' · ') || 'disk'}
                    </span>
                  </div>
                  <div className="mt-2 mb-1.5 flex justify-between tabular-nums" style={{ color: 'var(--text-secondary)' }}>
                    <span>
                      {d.used_gb} / {d.total_gb} GB used ({d.free_gb} GB free)
                    </span>
                    <span className="font-mono-code font-semibold">{d.used_pct}%</span>
                  </div>
                  <ProgressBar pct={d.used_pct} color={d.used_pct > 85 ? '#ef4444' : '#38bdf8'} />
                </div>
              ))}
            </div>
          )}
        </section>
      </div>

      {/* Network Interfaces */}
      <section
        className="rounded-xl border p-5"
        style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
      >
        <h2 className="mb-3.5 text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
          Network Interfaces ({(h.nets ?? []).length})
        </h2>
        <div className="overflow-x-auto">
          <table className="w-full text-left text-xs">
            <thead>
              <tr className="border-b" style={{ borderColor: 'var(--border-subtle)', color: 'var(--text-muted)' }}>
                <th className="py-2.5 pr-4">Interface</th>
                <th className="py-2.5 pr-4">Status</th>
                <th className="py-2.5 pr-4">Stack</th>
                <th className="py-2.5 pr-4 text-right">RX Rate</th>
                <th className="py-2.5 pr-4 text-right">TX Rate</th>
                <th className="py-2.5 pr-4 text-right">Total RX / TX</th>
                <th className="py-2.5 pr-4 text-right">Packets (R / S)</th>
                <th className="py-2.5 text-right">Errors (In / Out)</th>
              </tr>
            </thead>
            <tbody className="divide-y" style={{ borderColor: 'var(--border-subtle)' }}>
              {(h.nets ?? []).map((n) => (
                <tr key={n.name}>
                  <td className="py-2.5 pr-4 font-mono-code font-semibold">{n.name}</td>
                  <td className="py-2.5 pr-4">
                    <span
                      className={`rounded-full px-2 py-0.5 text-[10px] font-bold ${
                        n.up ? 'bg-emerald-500/15 text-emerald-400' : 'bg-red-500/15 text-red-400'
                      }`}
                    >
                      {n.up ? 'UP' : 'DOWN'}
                    </span>
                  </td>
                  <td className="py-2.5 pr-4 font-mono-code">
                    {[n.ipv4 && 'IPv4', n.ipv6 && 'IPv6'].filter(Boolean).join(' / ') || '—'}
                  </td>
                  <td className="py-2.5 pr-4 text-right font-mono-code tabular-nums text-emerald-400">
                    {formatRate(n.rx_kbps)}
                  </td>
                  <td className="py-2.5 pr-4 text-right font-mono-code tabular-nums text-amber-400">
                    {formatRate(n.tx_kbps)}
                  </td>
                  <td className="py-2.5 pr-4 text-right font-mono-code tabular-nums">
                    {formatBytes(n.rx_bytes)} / {formatBytes(n.tx_bytes)}
                  </td>
                  <td className="py-2.5 pr-4 text-right font-mono-code tabular-nums">
                    {formatCount(n.packets_recv)} / {formatCount(n.packets_sent)}
                  </td>
                  <td className="py-2.5 text-right font-mono-code tabular-nums">
                    {n.err_in} / {n.err_out}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </section>
    </div>
  );
}
