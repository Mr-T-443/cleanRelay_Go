import { useMemo, useState } from 'react';
import { FolderOpen, Layers, Plus, RefreshCw, Server, Trash2 } from 'lucide-react';
import { apiRequest, formatBytes } from '../lib/api';
import type { DashboardState, IndexedPath, TargetCacheMetrics } from '../types/api';

interface CacheManagerPanelProps {
  state: DashboardState;
  onNotify: (msg: string, tone?: 'info' | 'ok' | 'error') => void;
}

function statusBadgeStyle(status: string): string {
  switch (status) {
    case 'watching':
      return 'bg-emerald-500/15 text-emerald-400';
    case 'indexed':
      return 'bg-sky-500/15 text-sky-300';
    case 'capped':
      return 'bg-amber-500/15 text-amber-300';
    case 'error':
      return 'bg-red-500/15 text-red-400';
    default:
      return 'bg-slate-500/15 text-slate-400';
  }
}

export function CacheManagerPanel({ state, onNotify }: CacheManagerPanelProps) {
  const [activeTarget, setActiveTarget] = useState('local');
  const [newPath, setNewPath] = useState('');
  const [newExcludes, setNewExcludes] = useState('');
  const [newDepth, setNewDepth] = useState('0');
  const [busy, setBusy] = useState(false);

  const targets = useMemo(() => {
    const map = new Map<string, TargetCacheMetrics>();
    for (const t of state.cache.targets ?? []) {
      map.set(t.target.toLowerCase(), t);
    }
    const list: TargetCacheMetrics[] = [
      map.get('local') ?? {
        target: 'local',
        mode: 'fsnotify',
        enabled: true,
        files: state.cache.files,
        indexed_files: state.cache.indexed_files ?? 0,
        bytes_used: state.cache.bytes_used,
        hits: state.cache.hits,
        misses: state.cache.misses,
        hit_rate: state.cache.hit_rate,
        watched_dirs: state.cache.watched_dirs,
        watch_truncated: state.cache.watch_truncated,
        last_indexed_at: state.cache.last_indexed_at,
        roots: [],
      },
    ];
    for (const p of state.settings.ssh_profiles ?? []) {
      const existing = map.get(p.name.toLowerCase());
      list.push(
        existing ?? {
          target: p.name,
          mode: 'ttl',
          enabled: Boolean(p.cache_enabled),
          ttl_sec: p.cache_ttl_sec || 60,
          files: 0,
          indexed_files: 0,
          bytes_used: 0,
          hits: 0,
          misses: 0,
          hit_rate: 0,
          roots: (p.indexed_paths ?? []).map((rp) => ({
            path: rp.path,
            enabled: rp.enabled,
            watch: false,
            status: p.cache_enabled && rp.enabled ? 'indexed' : 'disabled',
            files: 0,
            exclude_globs: rp.exclude_globs,
            max_depth: rp.max_depth,
          })),
        },
      );
    }
    return list;
  }, [state.cache, state.settings.ssh_profiles]);

  const current = targets.find((t) => t.target === activeTarget) ?? targets[0];
  const isLocal = current.target === 'local';
  const sshProfile = !isLocal
    ? (state.settings.ssh_profiles ?? []).find((p) => p.name === current.target)
    : undefined;

  const configuredPaths: IndexedPath[] = useMemo(() => {
    if (isLocal) {
      if (state.settings.indexed_paths && state.settings.indexed_paths.length > 0) {
        return state.settings.indexed_paths;
      }
      return state.settings.project_root
        ? [{ path: state.settings.project_root, enabled: true, watch: true }]
        : [];
    }
    return sshProfile?.indexed_paths ?? [];
  }, [isLocal, sshProfile, state.settings.indexed_paths, state.settings.project_root]);

  const [ttlDraft, setTtlDraft] = useState<string>('');
  const effectiveTTL = ttlDraft !== '' ? ttlDraft : String(sshProfile?.cache_ttl_sec || current.ttl_sec || 60);

  async function saveTargetConfig(patch: {
    enabled?: boolean;
    ttl_sec?: number;
    indexed_paths?: IndexedPath[];
  }) {
    setBusy(true);
    try {
      await apiRequest('/api/cache/target/config', {
        target: current.target,
        ...patch,
      });
      onNotify(`Updated cache configuration for ${current.target}`, 'ok');
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Cache config update failed', 'error');
    } finally {
      setBusy(false);
    }
  }

  async function refreshTarget(onlyPath = '') {
    setBusy(true);
    try {
      await apiRequest('/api/cache/target/refresh', { target: current.target, path: onlyPath });
      onNotify(
        onlyPath ? `Refreshed ${onlyPath} on ${current.target}` : `Refreshed cache index for ${current.target}`,
        'ok',
      );
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Refresh failed', 'error');
    } finally {
      setBusy(false);
    }
  }

  async function clearTarget() {
    setBusy(true);
    try {
      await apiRequest('/api/cache/target/clear', { target: current.target });
      onNotify(`Cleared cache for ${current.target}`, 'ok');
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Clear failed', 'error');
    } finally {
      setBusy(false);
    }
  }

  async function pickLocalFolder() {
    try {
      const res = await apiRequest<{ status: string; path?: string }>('/api/cache/pick-path', {});
      if (res.status === 'ok' && res.path) {
        setNewPath(res.path);
      }
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Folder picker failed', 'error');
    }
  }

  function addPath() {
    const p = newPath.trim();
    if (!p) return;
    const excludes = newExcludes
      .split(',')
      .map((s) => s.trim())
      .filter(Boolean);
    const depth = Math.max(0, Number.parseInt(newDepth, 10) || 0);
    const next: IndexedPath[] = [
      ...configuredPaths,
      { path: p, enabled: true, watch: isLocal, exclude_globs: excludes, max_depth: depth },
    ];
    setNewPath('');
    setNewExcludes('');
    setNewDepth('0');
    void saveTargetConfig({ indexed_paths: next });
  }

  function togglePathField(idx: number, field: 'enabled' | 'watch') {
    const next = configuredPaths.map((p, i) => (i === idx ? { ...p, [field]: !p[field] } : p));
    void saveTargetConfig({ indexed_paths: next });
  }

  function removePath(idx: number) {
    const next = configuredPaths.filter((_, i) => i !== idx);
    void saveTargetConfig({ indexed_paths: next });
  }

  const memPct = state.cache.bytes_cap > 0 ? Math.min(100, Math.round((current.bytes_used / state.cache.bytes_cap) * 100)) : 0;

  return (
    <section
      className="rounded-xl border p-4"
      style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
    >
      <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <Layers className="h-4 w-4 text-sky-400" />
          <h2 className="text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
            Multi-Target Cache & Index Manager (Local + SSH)
          </h2>
        </div>

        <div className="flex flex-wrap items-center gap-1.5">
          {targets.map((t) => (
            <button
              key={t.target}
              type="button"
              onClick={() => {
                setActiveTarget(t.target);
                setTtlDraft('');
              }}
              className="flex items-center gap-1.5 rounded-lg border px-2.5 py-1 text-xs font-semibold cursor-pointer"
              style={{
                backgroundColor: current.target === t.target ? 'rgba(56,189,248,0.16)' : 'var(--bg-elevated)',
                borderColor: current.target === t.target ? 'var(--accent)' : 'var(--border-subtle)',
                color: current.target === t.target ? 'var(--accent)' : 'var(--text-secondary)',
              }}
            >
              <Server className="h-3 w-3" />
              {t.target === 'local' ? 'Local Host' : t.target}
              <span className="font-mono-code text-[10px] opacity-75">
                {t.mode === 'fsnotify' ? 'fsnotify' : t.enabled ? `TTL ${t.ttl_sec || 60}s` : 'off'}
              </span>
            </button>
          ))}
        </div>
      </div>

      {/* Per-target status bar */}
      <div
        className="mb-3 flex flex-wrap items-center justify-between gap-3 rounded-lg border p-3 text-xs"
        style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
      >
        <div className="flex flex-wrap items-center gap-3 font-mono-code tabular-nums">
          <span className="rounded bg-sky-500/15 px-2 py-0.5 font-semibold text-sky-300">
            {current.mode === 'fsnotify' ? 'fsnotify + stat' : `TTL ${current.ttl_sec || 60}s`}
          </span>
          <span>
            Cached: <strong>{current.files}</strong> · Indexed: <strong>{current.indexed_files}</strong>
          </span>
          <span>
            RAM: <strong>{formatBytes(current.bytes_used)}</strong> ({memPct}%)
          </span>
          <span>
            Hit Rate: <strong>{current.hit_rate}%</strong> ({current.hits}/{current.hits + current.misses})
          </span>
          {current.last_indexed_at && (
            <span style={{ color: 'var(--text-muted)' }}>Last: {current.last_indexed_at}</span>
          )}
        </div>

        <div className="flex flex-wrap items-center gap-2">
          {!isLocal && (
            <>
              <label className="flex items-center gap-1.5 text-xs cursor-pointer">
                <input
                  type="checkbox"
                  checked={Boolean(sshProfile?.cache_enabled)}
                  disabled={busy}
                  onChange={(e) => void saveTargetConfig({ enabled: e.target.checked })}
                  className="accent-sky-500"
                />
                Enable TTL Cache
              </label>
              <input
                type="number"
                min={5}
                max={3600}
                value={effectiveTTL}
                onChange={(e) => setTtlDraft(e.target.value)}
                onBlur={() => {
                  const v = Number.parseInt(effectiveTTL, 10);
                  if (!Number.isNaN(v) && v >= 5) {
                    void saveTargetConfig({ ttl_sec: v });
                  }
                }}
                className="w-16 rounded border px-2 py-1 font-mono-code text-xs"
                style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
                title="Cache TTL seconds (5-3600)"
              />
            </>
          )}
          <button
            type="button"
            disabled={busy}
            onClick={() => void refreshTarget()}
            className="flex items-center gap-1 rounded border px-2.5 py-1 text-xs font-medium hover:opacity-85 disabled:opacity-50 cursor-pointer"
            style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-strong)' }}
          >
            <RefreshCw className={`h-3 w-3 ${busy ? 'animate-spin' : ''}`} /> Refresh Target
          </button>
          <button
            type="button"
            disabled={busy}
            onClick={() => void clearTarget()}
            className="flex items-center gap-1 rounded border px-2.5 py-1 text-xs font-medium hover:opacity-85 disabled:opacity-50 cursor-pointer"
            style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
          >
            <Trash2 className="h-3 w-3" /> Clear
          </button>
        </div>
      </div>

      {/* Add Path row */}
      <div className="mb-3 flex flex-wrap items-center gap-2 text-xs">
        <input
          value={newPath}
          onChange={(e) => setNewPath(e.target.value)}
          placeholder={isLocal ? '/path/to/index (local)' : '/etc/config or /root (remote path)'}
          className="min-w-[220px] flex-1 rounded-lg border px-2.5 py-1.5 font-mono-code text-xs"
          style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
        />
        {isLocal && (
          <button
            type="button"
            onClick={() => void pickLocalFolder()}
            className="flex items-center gap-1 rounded-lg border px-2.5 py-1.5 text-xs hover:opacity-85 cursor-pointer"
            style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
            title="Pick folder"
          >
            <FolderOpen className="h-3.5 w-3.5" /> Browse
          </button>
        )}
        <input
          value={newExcludes}
          onChange={(e) => setNewExcludes(e.target.value)}
          placeholder="Exclude globs (e.g. *.log, dist)"
          className="w-48 rounded-lg border px-2.5 py-1.5 font-mono-code text-xs"
          style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
        />
        <input
          type="number"
          min={0}
          max={20}
          value={newDepth}
          onChange={(e) => setNewDepth(e.target.value)}
          className="w-20 rounded-lg border px-2.5 py-1.5 font-mono-code text-xs"
          style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
          title="Max depth (0 = default)"
        />
        <button
          type="button"
          disabled={!newPath.trim() || busy}
          onClick={addPath}
          className="flex items-center gap-1 rounded-lg bg-sky-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-sky-500 disabled:opacity-40 cursor-pointer"
        >
          <Plus className="h-3.5 w-3.5" /> Add Path
        </button>
      </div>

      {/* Configured Paths Table */}
      <div className="overflow-x-auto">
        <table className="w-full text-left text-xs">
          <thead>
            <tr className="border-b" style={{ borderColor: 'var(--border-subtle)', color: 'var(--text-muted)' }}>
              <th className="py-2 pr-3">Path</th>
              <th className="py-2 pr-3">Status</th>
              <th className="py-2 pr-3 text-right">Files</th>
              <th className="py-2 pr-3">Excludes / Depth</th>
              <th className="py-2 pr-3">Flags</th>
              <th className="py-2 text-right">Actions</th>
            </tr>
          </thead>
          <tbody className="divide-y" style={{ borderColor: 'var(--border-subtle)' }}>
            {configuredPaths.length === 0 ? (
              <tr>
                <td colSpan={6} className="py-4 text-center" style={{ color: 'var(--text-muted)' }}>
                  No custom paths configured for {current.target}. Add a path above to index on demand.
                </td>
              </tr>
            ) : (
              configuredPaths.map((p, idx) => {
                const live = (current.roots ?? []).find((r) => r.path === p.path);
                const status = live?.status ?? (p.enabled ? (isLocal && p.watch ? 'watching' : 'indexed') : 'disabled');
                return (
                  <tr key={`${p.path}-${idx}`}>
                    <td className="py-2 pr-3 font-mono-code font-medium">
                      <div>{p.path}</div>
                      {live?.error && <div className="text-[11px] text-red-400">{live.error}</div>}
                    </td>
                    <td className="py-2 pr-3">
                      <span className={`rounded px-1.5 py-0.5 text-[10px] font-bold uppercase ${statusBadgeStyle(status)}`}>
                        {status}
                      </span>
                    </td>
                    <td className="py-2 pr-3 text-right font-mono-code tabular-nums">{live?.files ?? 0}</td>
                    <td className="py-2 pr-3 font-mono-code text-[11px]" style={{ color: 'var(--text-muted)' }}>
                      {(p.exclude_globs ?? []).join(', ') || 'defaults'}
                      {p.max_depth ? ` · d≤${p.max_depth}` : ''}
                    </td>
                    <td className="py-2 pr-3">
                      <div className="flex items-center gap-2">
                        <label className="flex items-center gap-1 cursor-pointer">
                          <input
                            type="checkbox"
                            checked={p.enabled}
                            onChange={() => togglePathField(idx, 'enabled')}
                            className="accent-sky-500"
                          />
                          On
                        </label>
                        {isLocal && (
                          <label className="flex items-center gap-1 cursor-pointer">
                            <input
                              type="checkbox"
                              checked={p.watch}
                              onChange={() => togglePathField(idx, 'watch')}
                              className="accent-emerald-500"
                            />
                            Watch
                          </label>
                        )}
                      </div>
                    </td>
                    <td className="py-2 text-right">
                      <div className="inline-flex items-center gap-1">
                        <button
                          type="button"
                          onClick={() => void refreshTarget(p.path)}
                          className="rounded border px-2 py-0.5 text-[11px] hover:opacity-85 cursor-pointer"
                          style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
                          title="Refresh this path"
                        >
                          <RefreshCw className="h-3 w-3" />
                        </button>
                        <button
                          type="button"
                          onClick={() => removePath(idx)}
                          className="rounded border px-2 py-0.5 text-[11px] text-red-400 hover:opacity-85 cursor-pointer"
                          style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
                          title="Remove path"
                        >
                          <Trash2 className="h-3 w-3" />
                        </button>
                      </div>
                    </td>
                  </tr>
                );
              })
            )}
          </tbody>
        </table>
      </div>
    </section>
  );
}
