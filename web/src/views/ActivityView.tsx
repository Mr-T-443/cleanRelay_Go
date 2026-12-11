import { useMemo, useState } from 'react';
import { ChevronDown, ChevronRight, Copy, Folder, Loader2, Server, Trash2 } from 'lucide-react';
import { apiRequest, formatBytes, formatCount, prettyJSON, statusTone } from '../lib/api';
import type { AuditEntry, DashboardState, ToolMetric, UsageMetrics } from '../types/api';

interface ActivityViewProps {
  state: DashboardState;
  onNotify: (msg: string, tone?: 'info' | 'ok' | 'error') => void;
}

type FilterKind = 'all' | 'ok' | 'errors' | 'approval' | 'ssh' | 'cache';

function formatTokenCell(total: number, actual: number, estimated: number) {
  if (total === 0) return { text: '0', tag: '' };
  if (actual > 0 && estimated === 0) return { text: formatCount(actual), tag: 'actual' };
  if (actual === 0 && estimated > 0) return { text: `~${formatCount(estimated)}`, tag: 'est' };
  return { text: `${formatCount(total)}`, tag: `${formatCount(actual)} act / ~${formatCount(estimated)} est` };
}

function callTokens(u?: UsageMetrics) {
  const inActual = u?.input_tokens != null;
  const outActual = u?.output_tokens != null;
  const inVal = inActual ? u!.input_tokens! : (u?.est_input_tokens ?? 0);
  const outVal = outActual ? u!.output_tokens! : (u?.est_output_tokens ?? 0);
  const source = u?.token_source || (inActual && outActual ? 'actual' : inActual || outActual ? 'mixed' : 'estimated');
  return { inVal, outVal, inActual, outActual, source };
}

export function ActivityView({ state, onNotify }: ActivityViewProps) {
  const [filter, setFilter] = useState<FilterKind>('all');
  const [toolFilter, setToolFilter] = useState('all');
  const [deviceFilter, setDeviceFilter] = useState('all');
  const [sshFilter, setSshFilter] = useState('all');
  const [sessionFilter, setSessionFilter] = useState('all');
  const [projectFilter, setProjectFilter] = useState('all');
  const [query, setQuery] = useState('');
  const [openIds, setOpenIds] = useState<Set<string>>(new Set());
  const [fullCache, setFullCache] = useState<Record<string, AuditEntry>>({});
  const [loadingIds, setLoadingIds] = useState<Set<string>>(new Set());

  const filterOptions = useMemo(() => {
    const devices = new Set<string>(['local']);
    const sshProfiles = new Set<string>();
    const sessions = new Map<string, string>();
    const projects = new Set<string>();
    const tools = new Set<string>(state.tools.map((t) => t.name));

    for (const p of state.settings.ssh_profiles ?? []) {
      devices.add(p.name);
      sshProfiles.add(p.name);
    }
    for (const a of state.audit) {
      tools.add(a.tool);
      if (a.device) devices.add(a.device);
      if (a.ssh_profile) sshProfiles.add(a.ssh_profile);
      if (a.session_id) {
        sessions.set(a.session_id, a.client_name ? `${a.client_name} (${a.session_id.slice(0, 10)})` : a.session_id);
      }
      if (a.working_dir) projects.add(a.working_dir);
    }
    return {
      tools: Array.from(tools).sort(),
      devices: Array.from(devices).sort(),
      sshProfiles: Array.from(sshProfiles).sort(),
      sessions: Array.from(sessions.entries()),
      projects: Array.from(projects).sort(),
    };
  }, [state.audit, state.settings.ssh_profiles, state.tools]);

  const totals = useMemo(() => {
    const agg = { calls: 0, errors: 0, bytes: 0, inTok: 0, outTok: 0, actIn: 0, actOut: 0, estIn: 0, estOut: 0 };
    for (const m of state.tool_metrics) {
      agg.calls += m.calls;
      agg.errors += m.errors;
      agg.bytes += m.total_bytes;
      agg.inTok += m.input_tokens ?? 0;
      agg.outTok += m.output_tokens ?? 0;
      agg.actIn += m.actual_input_tokens ?? 0;
      agg.actOut += m.actual_output_tokens ?? 0;
      agg.estIn += m.estimated_input_tokens ?? 0;
      agg.estOut += m.estimated_output_tokens ?? 0;
    }
    return agg;
  }, [state.tool_metrics]);

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase();
    return state.audit.filter((a) => {
      if (filter === 'ok' && a.status !== 'allowed' && a.status !== 'approved') return false;
      if (filter === 'errors' && (a.status === 'allowed' || a.status === 'approved' || a.status === 'running')) return false;
      if (filter === 'approval' && !['waiting_approval', 'approved', 'denied', 'blocked_safety'].includes(a.status)) return false;
      if (filter === 'ssh' && !a.ssh_profile && !a.ssh_target && a.device === 'local') return false;
      if (filter === 'cache' && !a.cache_hit) return false;
      if (toolFilter !== 'all' && a.tool !== toolFilter) return false;
      if (deviceFilter !== 'all' && (a.device || 'local') !== deviceFilter) return false;
      if (sshFilter !== 'all' && (a.ssh_profile || '') !== sshFilter) return false;
      if (sessionFilter !== 'all' && (a.session_id || '') !== sessionFilter) return false;
      if (projectFilter !== 'all' && (a.working_dir || '') !== projectFilter) return false;
      if (q) {
        const hay = [
          a.tool,
          a.target,
          a.status,
          a.decision ?? '',
          a.error ?? '',
          a.device ?? '',
          a.ssh_profile ?? '',
          a.ssh_target ?? '',
          a.working_dir ?? '',
          a.session_id ?? '',
          a.client_name ?? '',
          (a.paths ?? []).join(' '),
          a.args,
        ]
          .join(' ')
          .toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });
  }, [state.audit, filter, toolFilter, deviceFilter, sshFilter, sessionFilter, projectFilter, query]);

  async function loadFullEntry(id: string) {
    if (fullCache[id] || loadingIds.has(id)) return;
    setLoadingIds((prev) => new Set(prev).add(id));
    try {
      const res = await apiRequest<{ entry: AuditEntry }>(`/api/audit/${encodeURIComponent(id)}`);
      if (res.entry) {
        setFullCache((prev) => ({ ...prev, [id]: res.entry }));
      }
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Failed to load full MCP payload', 'error');
    } finally {
      setLoadingIds((prev) => {
        const next = new Set(prev);
        next.delete(id);
        return next;
      });
    }
  }

  function toggleOpen(entry: AuditEntry) {
    const willOpen = !openIds.has(entry.id);
    setOpenIds((prev) => {
      const next = new Set(prev);
      if (next.has(entry.id)) next.delete(entry.id);
      else next.add(entry.id);
      return next;
    });
    if (willOpen && (entry.args_clipped || entry.result_clipped)) {
      void loadFullEntry(entry.id);
    }
  }

  function copyPayload(label: string, text: string) {
    void navigator.clipboard.writeText(text).then(() => onNotify(`${label} copied`, 'ok'));
  }

  async function clearHistory() {
    try {
      await apiRequest('/api/audit/clear', {});
      setOpenIds(new Set());
      setFullCache({});
      onNotify('Execution history cleared', 'ok');
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Clear failed', 'error');
    }
  }

  function renderToolRow(t: { name: string; description: string; mode: string }, m?: ToolMetric) {
    const inCell = formatTokenCell(m?.input_tokens ?? 0, m?.actual_input_tokens ?? 0, m?.estimated_input_tokens ?? 0);
    const outCell = formatTokenCell(m?.output_tokens ?? 0, m?.actual_output_tokens ?? 0, m?.estimated_output_tokens ?? 0);
    return (
      <tr key={t.name}>
        <td className="py-2.5 pr-3">
          <div className="font-mono-code font-semibold">{t.name}</div>
          <div className="text-[11px]" style={{ color: 'var(--text-muted)' }}>
            {t.description}
          </div>
        </td>
        <td className="py-2.5 pr-3 uppercase" style={{ color: 'var(--text-secondary)' }}>
          {t.mode}
        </td>
        <td className="py-2.5 pr-3 text-right font-mono-code tabular-nums">{m?.calls ?? 0}</td>
        <td
          className="py-2.5 pr-3 text-right font-mono-code tabular-nums"
          style={{ color: m?.errors ? 'var(--danger)' : undefined }}
        >
          {m?.errors ?? 0}
        </td>
        <td className="py-2.5 pr-3 text-right font-mono-code tabular-nums">{m ? `${m.avg_ms}ms` : '—'}</td>
        <td className="py-2.5 pr-3 text-right font-mono-code tabular-nums">{m ? `${m.p95_ms}ms` : '—'}</td>
        <td className="py-2.5 pr-3 text-right font-mono-code tabular-nums">{m ? `${m.max_ms}ms` : '—'}</td>
        <td className="py-2.5 pr-3 text-right font-mono-code tabular-nums">{m ? `${m.last_ms}ms` : '—'}</td>
        <td className="py-2.5 pr-3 text-right font-mono-code tabular-nums">
          {m ? formatBytes(m.total_bytes) : '—'}
        </td>
        <td className="py-2.5 pr-3 text-right font-mono-code tabular-nums" title={inCell.tag || undefined}>
          <span>{inCell.text}</span>
          {inCell.tag && (
            <span className="ml-1 text-[10px]" style={{ color: inCell.tag === 'actual' ? '#34d399' : 'var(--text-muted)' }}>
              {inCell.tag === 'actual' ? 'act' : inCell.tag === 'est' ? 'est' : 'mix'}
            </span>
          )}
        </td>
        <td className="py-2.5 text-right font-mono-code tabular-nums" title={outCell.tag || undefined}>
          <span>{outCell.text}</span>
          {outCell.tag && (
            <span className="ml-1 text-[10px]" style={{ color: outCell.tag === 'actual' ? '#34d399' : 'var(--text-muted)' }}>
              {outCell.tag === 'actual' ? 'act' : outCell.tag === 'est' ? 'est' : 'mix'}
            </span>
          )}
        </td>
      </tr>
    );
  }

  const totalInFmt = formatTokenCell(totals.inTok, totals.actIn, totals.estIn);
  const totalOutFmt = formatTokenCell(totals.outTok, totals.actOut, totals.estOut);

  return (
    <div className="space-y-5">
      <section
        className="rounded-xl border p-4"
        style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
      >
        <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
          <h2 className="text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
            MCP Tool Performance ({state.tools.length} Tools Registered)
          </h2>
          <div className="flex flex-wrap items-center gap-3 font-mono-code text-xs tabular-nums">
            <span style={{ color: 'var(--text-secondary)' }}>
              Total Tokens: <strong>{formatCount(totals.inTok + totals.outTok)}</strong> ({totalInFmt.text} in /{' '}
              {totalOutFmt.text} out)
            </span>
            <span className="text-[11px]" style={{ color: 'var(--text-muted)' }}>
              Actual: {formatCount(totals.actIn + totals.actOut)} · Est (~4ch/tok):{' '}
              {formatCount(totals.estIn + totals.estOut)}
            </span>
          </div>
        </div>
        <div className="overflow-x-auto">
          <table className="w-full text-left text-xs">
            <thead>
              <tr className="border-b" style={{ borderColor: 'var(--border-subtle)', color: 'var(--text-muted)' }}>
                <th className="py-2 pr-3">Tool</th>
                <th className="py-2 pr-3">Category</th>
                <th className="py-2 pr-3 text-right">Calls</th>
                <th className="py-2 pr-3 text-right">Errors</th>
                <th className="py-2 pr-3 text-right">Avg</th>
                <th className="py-2 pr-3 text-right">P95</th>
                <th className="py-2 pr-3 text-right">Max</th>
                <th className="py-2 pr-3 text-right">Last</th>
                <th className="py-2 pr-3 text-right">Payload</th>
                <th className="py-2 pr-3 text-right">Input Tokens</th>
                <th className="py-2 text-right">Output Tokens</th>
              </tr>
            </thead>
            <tbody className="divide-y" style={{ borderColor: 'var(--border-subtle)' }}>
              {state.tools.map((t) => renderToolRow(t, state.tool_metrics.find((x) => x.name === t.name)))}
            </tbody>
            <tfoot>
              <tr
                className="border-t-2 font-semibold"
                style={{ borderColor: 'var(--border-strong)', backgroundColor: 'var(--bg-elevated)' }}
              >
                <td className="py-2.5 pr-3 pl-2">Overall Totals</td>
                <td className="py-2.5 pr-3 uppercase" style={{ color: 'var(--text-muted)' }}>
                  ALL
                </td>
                <td className="py-2.5 pr-3 text-right font-mono-code tabular-nums">{totals.calls}</td>
                <td
                  className="py-2.5 pr-3 text-right font-mono-code tabular-nums"
                  style={{ color: totals.errors ? 'var(--danger)' : undefined }}
                >
                  {totals.errors}
                </td>
                <td className="py-2.5 pr-3 text-right font-mono-code tabular-nums">{state.stats.avg_latency_ms}ms</td>
                <td className="py-2.5 pr-3 text-right">—</td>
                <td className="py-2.5 pr-3 text-right">—</td>
                <td className="py-2.5 pr-3 text-right">—</td>
                <td className="py-2.5 pr-3 text-right font-mono-code tabular-nums">{formatBytes(totals.bytes)}</td>
                <td className="py-2.5 pr-3 text-right font-mono-code tabular-nums" title={totalInFmt.tag}>
                  {totalInFmt.text}
                </td>
                <td className="py-2.5 pr-2 text-right font-mono-code tabular-nums" title={totalOutFmt.tag}>
                  {totalOutFmt.text}
                </td>
              </tr>
            </tfoot>
          </table>
        </div>
      </section>

      <section
        className="rounded-xl border p-4"
        style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
      >
        <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-1.5">
            {(['all', 'ok', 'errors', 'approval', 'ssh', 'cache'] as FilterKind[]).map((f) => (
              <button
                key={f}
                type="button"
                onClick={() => setFilter(f)}
                className="rounded-lg border px-2.5 py-1 text-xs font-medium capitalize cursor-pointer"
                style={{
                  backgroundColor: filter === f ? 'var(--accent-strong)' : 'var(--bg-elevated)',
                  borderColor: filter === f ? 'var(--accent)' : 'var(--border-subtle)',
                  color: filter === f ? '#fff' : 'var(--text-secondary)',
                }}
              >
                {f}
              </button>
            ))}
            <span className="ml-1 font-mono-code text-xs tabular-nums" style={{ color: 'var(--text-muted)' }}>
              {filtered.length} / {state.audit.length}
            </span>
          </div>

          <button
            type="button"
            onClick={() => void clearHistory()}
            className="flex items-center gap-1 rounded-lg border px-2.5 py-1.5 text-xs hover:opacity-85 cursor-pointer"
            style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
          >
            <Trash2 className="h-3.5 w-3.5" /> Clear
          </button>
        </div>

        <div className="mb-3 grid grid-cols-1 gap-2 sm:grid-cols-2 lg:grid-cols-6">
          <select
            value={toolFilter}
            onChange={(e) => setToolFilter(e.target.value)}
            className="rounded-lg border px-2.5 py-1.5 text-xs"
            style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
          >
            <option value="all">All Tools</option>
            {filterOptions.tools.map((t) => (
              <option key={t} value={t}>
                Tool: {t}
              </option>
            ))}
          </select>

          <select
            value={deviceFilter}
            onChange={(e) => setDeviceFilter(e.target.value)}
            className="rounded-lg border px-2.5 py-1.5 text-xs"
            style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
          >
            <option value="all">All Devices</option>
            {filterOptions.devices.map((d) => (
              <option key={d} value={d}>
                Device: {d}
              </option>
            ))}
          </select>

          <select
            value={sshFilter}
            onChange={(e) => setSshFilter(e.target.value)}
            className="rounded-lg border px-2.5 py-1.5 text-xs"
            style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
          >
            <option value="all">All SSH Profiles</option>
            {filterOptions.sshProfiles.map((p) => (
              <option key={p} value={p}>
                SSH: {p}
              </option>
            ))}
          </select>

          <select
            value={sessionFilter}
            onChange={(e) => setSessionFilter(e.target.value)}
            className="rounded-lg border px-2.5 py-1.5 font-mono-code text-xs"
            style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
          >
            <option value="all">All Sessions ({filterOptions.sessions.length})</option>
            {filterOptions.sessions.map(([id, label]) => (
              <option key={id} value={id}>
                {label}
              </option>
            ))}
          </select>

          <select
            value={projectFilter}
            onChange={(e) => setProjectFilter(e.target.value)}
            className="rounded-lg border px-2.5 py-1.5 font-mono-code text-xs"
            style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
          >
            <option value="all">All Project Paths ({filterOptions.projects.length})</option>
            {filterOptions.projects.map((p) => (
              <option key={p} value={p}>
                {p}
              </option>
            ))}
          </select>

          <input
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="Search args, paths, target, error..."
            className="rounded-lg border px-3 py-1.5 text-xs"
            style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
          />
        </div>

        <div className="space-y-1.5">
          {filtered.length === 0 ? (
            <div className="py-8 text-center text-sm" style={{ color: 'var(--text-muted)' }}>
              No matching MCP tool executions.
            </div>
          ) : (
            filtered.slice(0, 200).map((summary) => {
              const entry = fullCache[summary.id] ?? summary;
              const isOpen = openIds.has(entry.id);
              const isLoadingFull = loadingIds.has(entry.id);
              const tone = statusTone(entry.status);
              const tok = callTokens(entry.usage);
              const badgeColor =
                tone === 'ok'
                  ? 'bg-emerald-500/15 text-emerald-400'
                  : tone === 'warn'
                    ? 'bg-amber-500/15 text-amber-300'
                    : tone === 'info'
                      ? 'bg-sky-500/15 text-sky-300'
                      : 'bg-red-500/15 text-red-400';

              return (
                <div
                  key={entry.id}
                  className="overflow-hidden rounded-lg border"
                  style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
                >
                  <button
                    type="button"
                    onClick={() => toggleOpen(summary)}
                    className="grid w-full grid-cols-[20px_64px_66px_100px_1fr_auto] items-center gap-2 px-3 py-2 text-left text-xs cursor-pointer"
                  >
                    {isOpen ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
                    <span className="font-mono-code tabular-nums" style={{ color: 'var(--text-muted)' }}>
                      {entry.ts}
                    </span>
                    <span className="font-mono-code font-semibold">{entry.tool}</span>
                    <span>
                      <span className={`rounded px-1.5 py-0.5 text-[10px] font-bold uppercase ${badgeColor}`}>
                        {entry.status}
                      </span>
                    </span>
                    <span className="flex min-w-0 items-center gap-1.5 truncate font-mono-code">
                      <span
                        className="shrink-0 rounded px-1.5 py-0.5 text-[10px] font-semibold"
                        style={{
                          backgroundColor: entry.ssh_profile ? 'rgba(245,158,11,0.16)' : 'rgba(56,189,248,0.12)',
                          color: entry.ssh_profile ? '#fbbf24' : '#38bdf8',
                        }}
                      >
                        {entry.ssh_profile ? `ssh:${entry.ssh_profile}` : entry.device || 'local'}
                      </span>
                      {entry.client_name && (
                        <span className="shrink-0 rounded bg-purple-500/15 px-1.5 py-0.5 text-[10px] text-purple-300">
                          {entry.client_name}
                        </span>
                      )}
                      <span className="truncate" style={{ color: 'var(--text-secondary)' }}>
                        {entry.target || entry.error || entry.args}
                      </span>
                    </span>
                    <span className="font-mono-code text-right tabular-nums" style={{ color: 'var(--text-muted)' }}>
                      {tok.inVal + tok.outVal > 0 && (
                        <span className="mr-2">
                          {tok.source === 'actual' ? '' : '~'}
                          {formatCount(tok.inVal)}/{formatCount(tok.outVal)} tok
                        </span>
                      )}
                      {entry.cache_hit ? 'HIT · ' : ''}
                      {entry.status === 'running' || entry.status === 'waiting_approval' ? '...' : `${entry.ms}ms`}
                    </span>
                  </button>

                  {isOpen && (
                    <div
                      className="space-y-2.5 border-t p-3 text-xs"
                      style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
                    >
                      <div className="flex flex-wrap items-center gap-x-4 gap-y-1.5" style={{ color: 'var(--text-secondary)' }}>
                        <span>Mode: <strong>{entry.mode}</strong></span>
                        {entry.decision && <span>Decision: <strong>{entry.decision}</strong></span>}
                        <span>Exec: <strong>{entry.exec_ms ?? 0}ms</strong></span>
                        <span>Gate Wait: <strong>{entry.gate_wait_ms ?? 0}ms</strong></span>
                        <span>
                          Payload: <strong>{formatBytes(entry.usage?.req_bytes ?? entry.args_len ?? 0)}</strong> in /{' '}
                          <strong>{formatBytes(entry.usage?.resp_bytes ?? entry.result_len ?? 0)}</strong> out
                        </span>
                        <span className="inline-flex items-center gap-1">
                          Tokens:{' '}
                          <strong>
                            {tok.inActual ? '' : '~'}
                            {formatCount(tok.inVal)} in
                          </strong>{' '}
                          /{' '}
                          <strong>
                            {tok.outActual ? '' : '~'}
                            {formatCount(tok.outVal)} out
                          </strong>
                          <span
                            className={`rounded px-1.5 py-0.5 text-[10px] font-semibold uppercase ${
                              tok.source === 'actual'
                                ? 'bg-emerald-500/20 text-emerald-300'
                                : tok.source === 'mixed'
                                  ? 'bg-sky-500/20 text-sky-300'
                                  : 'bg-slate-500/20 text-slate-300'
                            }`}
                          >
                            {tok.source === 'actual' ? 'Actual' : tok.source === 'mixed' ? 'Mixed' : 'Estimated'}
                          </span>
                        </span>
                        {entry.usage?.model && <span>Model: <strong>{entry.usage.model}</strong></span>}
                        {entry.usage?.cost_usd != null && (
                          <span>Cost: <strong>${entry.usage.cost_usd.toFixed(4)}</strong></span>
                        )}
                      </div>

                      <div
                        className="flex flex-wrap items-center gap-x-4 gap-y-1 rounded-lg border px-2.5 py-1.5 font-mono-code text-[11px]"
                        style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
                      >
                        <span className="inline-flex items-center gap-1">
                          <Server className="h-3 w-3 text-sky-400" />
                          Device: <strong>{entry.device || 'local'}</strong>
                          {entry.ssh_profile && ` (profile: ${entry.ssh_profile})`}
                          {entry.ssh_target && ` · ${entry.ssh_target}`}
                        </span>
                        {entry.working_dir && (
                          <span className="inline-flex items-center gap-1">
                            <Folder className="h-3 w-3 text-amber-400" />
                            CWD: <strong>{entry.working_dir}</strong>
                          </span>
                        )}
                        {entry.session_id && (
                          <span>
                            Session: <strong>{entry.client_name ? `${entry.client_name} · ` : ''}{entry.session_id}</strong>
                          </span>
                        )}
                      </div>

                      {entry.paths && entry.paths.length > 0 && (
                        <div className="flex flex-wrap items-center gap-1.5">
                          <span className="text-[11px] font-semibold" style={{ color: 'var(--text-muted)' }}>
                            Paths:
                          </span>
                          {entry.paths.map((p) => (
                            <span
                              key={p}
                              className="rounded border px-1.5 py-0.5 font-mono-code text-[11px]"
                              style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
                            >
                              {p}
                            </span>
                          ))}
                        </div>
                      )}

                      {entry.error && (
                        <div className="rounded-lg border border-red-500/40 bg-red-500/10 p-2.5 text-red-300">
                          <strong>Error:</strong> {entry.error}
                          {entry.hint && <div className="mt-1 opacity-90">Hint: {entry.hint}</div>}
                        </div>
                      )}

                      <div>
                        <div className="mb-1 flex items-center justify-between">
                          <span className="font-semibold" style={{ color: 'var(--text-muted)' }}>
                            Full MCP Request Arguments ({formatBytes(entry.args_len ?? entry.args.length)})
                            {isLoadingFull && (
                              <span className="ml-2 inline-flex items-center gap-1 text-sky-400">
                                <Loader2 className="h-3 w-3 animate-spin" /> Loading full payload...
                              </span>
                            )}
                          </span>
                          <button
                            type="button"
                            onClick={() => copyPayload('Request Arguments', prettyJSON(entry.args))}
                            className="flex items-center gap-1 text-[11px] text-sky-400 hover:underline cursor-pointer"
                          >
                            <Copy className="h-3 w-3" /> Copy
                          </button>
                        </div>
                        <pre
                          className="font-mono-code max-h-96 overflow-auto rounded border p-2 whitespace-pre-wrap break-words"
                          style={{ borderColor: 'var(--border-subtle)' }}
                        >
                          {prettyJSON(entry.args)}
                        </pre>
                      </div>

                      {entry.result && (
                        <div>
                          <div className="mb-1 flex items-center justify-between">
                            <span className="font-semibold" style={{ color: 'var(--text-muted)' }}>
                              Full MCP Response ({formatBytes(entry.result_len ?? entry.result.length)})
                              {summary.result_clipped && !fullCache[summary.id] && !isLoadingFull && (
                                <button
                                  type="button"
                                  onClick={() => void loadFullEntry(summary.id)}
                                  className="ml-2 text-sky-400 underline cursor-pointer"
                                >
                                  Load full un-truncated response
                                </button>
                              )}
                            </span>
                            <button
                              type="button"
                              onClick={() => copyPayload('MCP Response', entry.result ?? '')}
                              className="flex items-center gap-1 text-[11px] text-sky-400 hover:underline cursor-pointer"
                            >
                              <Copy className="h-3 w-3" /> Copy
                            </button>
                          </div>
                          <pre
                            className="font-mono-code max-h-[32rem] overflow-auto rounded border p-2 whitespace-pre-wrap break-words"
                            style={{ borderColor: 'var(--border-subtle)' }}
                          >
                            {entry.result}
                          </pre>
                        </div>
                      )}
                    </div>
                  )}
                </div>
              );
            })
          )}
        </div>
      </section>
    </div>
  );
}
