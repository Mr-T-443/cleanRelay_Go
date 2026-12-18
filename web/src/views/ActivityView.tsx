import { memo, useEffect, useMemo, useState } from 'react';
import {
  Activity, Pause, Play, Search, SlidersHorizontal, RotateCcw,
  ChevronDown,
  ChevronRight,
  ChevronsDownUp,
  ChevronsUpDown,
  Copy,
  Folder,
  Loader2,
  Server,
  Square,
  Trash2,
  WrapText,
} from 'lucide-react';
import { previewRequest } from '../lib/preview';
import { CommandPreview, RequestPreview } from '../components/RequestPreview';
import { SyntaxCode } from '../components/SyntaxCode';
import { apiRequest, copyToClipboard, formatBytes, formatCount, statusTone } from '../lib/api';
import type { AuditEntry, DashboardState, ToolMetric, UsageMetrics } from '../types/api';

interface ActivityViewProps {
  state: DashboardState;
  onNotify: (msg: string, tone?: 'info' | 'ok' | 'error') => void;
  onRefresh?: () => void;
}

type FilterKind = 'all' | 'ok' | 'errors' | 'approval' | 'ssh';
type DetailTab = 'overview' | 'request' | 'command' | 'response' | 'raw';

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

function toolAccent(tool: string): { bg: string; fg: string } {
  switch (tool) {
    case 'read':
    case 'search':
      return { bg: 'rgba(56,189,248,0.14)', fg: 'var(--tool-read)' };
    case 'write':
    case 'manage':
      return { bg: 'rgba(245,158,11,0.16)', fg: 'var(--tool-write)' };
    case 'exec':
    case 'batch':
      return { bg: 'rgba(168,85,247,0.16)', fg: 'var(--tool-exec)' };
    case 'history':
      return { bg: 'rgba(20,184,166,0.16)', fg: 'var(--accent)' };
    default:
      return { bg: 'rgba(148,163,184,0.16)', fg: 'var(--text-secondary)' };
  }
}

type Arguments = Record<string, unknown>;

function readSummary(a: Arguments){
  if (Array.isArray(a.paths) && a.paths.length > 0) return `${a.paths.length} files (${String(a.paths[0])}${a.paths.length > 1 ? ', ...' : ''})`;
  const p = String(a.path || '.');
  if (a.tree) return `tree ${p}`;
  if (a.start || a.end) return `${p} (L${a.start ?? 1}-${a.end ?? 'end'})`;
  return p;
}

function writeSummary(a: Arguments, entry: AuditEntry){
  if (Array.isArray(a.files) && a.files.length > 0) return `write ${a.files.length} files`;
  const p = String(a.path || '');
  const tag = a.dry_run ? ' [dry-run]' : a.edits ? ` (${Array.isArray(a.edits) ? a.edits.length : 1} edits)` : '';
  return `${p}${tag}` || entry.target;
}

function searchSummary(a: Arguments){
  const q = String(a.query || '');
  const g = a.glob ? ` (${String(a.glob)})` : '';
  return `"${q}"${g}`;
}

function execSummary(a: Arguments, entry: AuditEntry){
  if (Array.isArray(a.cmds) && a.cmds.length > 0) return `${a.cmds.length} commands: ${String(a.cmds[0])}`;
  if (a.action && a.action !== 'run') return `${String(a.action)} ${String(a.id || a.cmd || '')}`.trim();
  return String(a.cmd || entry.target || '');
}

function batchSummary(a: Arguments){
  const n = Array.isArray(a.steps) ? a.steps.length : 0;
  return `${n} DAG step(s)${a.fail_fast ? ' [fail-fast]' : ''}`;
}

function manageSummary(a: Arguments){
  return `${String(a.op || '')} ${String(a.path || (Array.isArray(a.args) ? a.args.join(' ') : ''))}`.trim();
}

function historySummary(a: Arguments){
  return `${String(a.op || '')} ${String(a.query || a.id || '')}`.trim();
}

const summaries: Record<string, (args: Arguments, entry: AuditEntry) => string> = {
  read: readSummary, write: writeSummary, search: searchSummary, exec: execSummary,
  batch: batchSummary, manage: manageSummary, history: historySummary,
};

function summarizeCall(entry: AuditEntry): string {
  const fallback = entry.target || entry.error || entry.args;
  try {
    if (!Object.hasOwn(summaries,entry.tool)) return fallback;
    return summaries[entry.tool](JSON.parse(entry.args || '{}'),entry);
  } catch {
    return fallback;
  }
}

interface ActivityRowProps {
  summary: AuditEntry;
  isOpen: boolean;
  onToggle: (entry: AuditEntry) => void;
  onCopy: (label: string, text: string) => void;
}

const ActivityRow = memo(function ActivityRow({
  summary,
  isOpen,
  onToggle,
  onCopy,
}: ActivityRowProps) {
  const [tab, setTab] = useState<DetailTab>('overview');
  const [wrap, setWrap] = useState(true);
  const [fullEntry,setFullEntry]=useState<AuditEntry>();
  const [attempt,retry]=useState(0);
  const [isLoadingFull,setLoading]=useState(false);
  const [detailError,setDetailError]=useState(false);
  const loadFull=()=>retry(n=>n+1);
  const clipped=summary.args_clipped || summary.result_clipped;
  useEffect(()=>{
    if (!isOpen || !clipped) return;
    let active=true;
    setLoading(true);
    setDetailError(false);
    apiRequest<{entry:AuditEntry}>('/api/audit/'+encodeURIComponent(summary.id))
      .then(({entry})=>{ if(active) setFullEntry(entry) })
      .catch(()=>{ if(active) setDetailError(true) })
      .finally(()=>{ if(active) setLoading(false) });
    return ()=>{active=false};
  },[isOpen,clipped,summary.id,summary.status,attempt]);
  const entry = fullEntry ?? summary;
  const preview = useMemo(() => previewRequest(isOpen ? entry.args : ''), [isOpen, entry.args]);
  const raw = isOpen ? ['=== REQUEST ===', entry.args, '', '=== RESPONSE ===', entry.result ?? entry.error ?? ''].join('\n') : '';
  const requestText = tab === 'command' ? preview.command : preview.text;
  const tone = statusTone(entry.status);
  const tok = callTokens(entry.usage);
  const tAccent = toolAccent(entry.tool);
  const summaryText = useMemo(() => summarizeCall(entry), [entry]);

  function renderTiming() {
    return (
          <span className="flex items-center gap-1.5 font-mono-code text-right tabular-nums" style={{ color: 'var(--text-muted)' }}>
            {tok.inVal + tok.outVal > 0 && (
              <span>
                {tok.source === 'actual' ? '' : '~'}
                {formatCount(tok.inVal)}/{formatCount(tok.outVal)}t
              </span>
            )}
            <span>{entry.status === 'running' || entry.status === 'waiting_approval' ? '...' : `${entry.ms}ms`}</span>
          </span>
    );
  }

  function renderSummary() {
    const badgeColor = {
      ok: 'bg-emerald-500/15 text-emerald-400',
      warn: 'bg-amber-500/15 text-amber-300',
      info: 'bg-sky-500/15 text-sky-300',
      danger: 'bg-red-500/15 text-red-400',
    }[tone];
    return (
      <>
        <button
          type="button"
          onClick={() => onToggle(summary)}
          aria-expanded={isOpen} className="call-row" data-tone={tone}
        >
          {isOpen ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
          <span className="font-mono-code tabular-nums" style={{ color: 'var(--text-muted)' }}>
            {entry.ts}
          </span>
          <span>
            <span
              className="rounded px-1.5 py-0.5 font-mono-code text-[11px] font-bold"
              style={{ backgroundColor: tAccent.bg, color: tAccent.fg }}
            >
              {entry.tool}
            </span>
          </span>
          <span>
            <span className={`rounded px-1.5 py-0.5 text-[10px] font-bold uppercase ${badgeColor}`}>
              {entry.status}
            </span>
          </span>
          <span className="min-w-0">
            <span className="flex items-center gap-2">
              <strong className="truncate">{sourceLabel(entry)}</strong>
              <span className="truncate text-[11px]" style={{color:'var(--text-secondary)'}}>{entry.ssh_profile || entry.device || 'local'} {entry.model_id && entry.model_id !== 'unknown' && '· ' + entry.model_id}</span>
            </span>
            <span className="block truncate" style={{color: entry.error ? 'var(--danger)' : 'var(--text-secondary)'}}>
              {entry.error || summaryText || entry.descrip}
            </span>
          </span>
          {renderTiming()}
        </button>
      </>
    );
  }

  function renderTabs() {
    return (
      <>
        <div className="segmented">
          {(['overview', 'request', ...(preview.command ? ['command'] : []), 'response', 'raw'] as DetailTab[]).map((dt) => (
            <button
              key={dt}
              type="button"
              onClick={() => setTab(dt)}
              aria-pressed={tab === dt}
            >
              {dt === 'request' ? preview.format : dt}
            </button>
          ))}
          {isLoadingFull && (
            <span className="ml-2 inline-flex items-center gap-1 text-[11px] text-sky-400">
              <Loader2 className="h-3 w-3 animate-spin" /> Loading full payload...
            </span>
          )}
          {detailError && <span role="alert">Full payload unavailable</span>}
          {(summary.args_clipped || summary.result_clipped) && !fullEntry && !isLoadingFull && (
            <button
              type="button"
              onClick={() => loadFull()}
              className="ml-2 text-[11px] text-sky-400 underline cursor-pointer"
            >
              Load un-truncated
            </button>
          )}
        </div>
      </>
    );
  }

  function renderCopyControls() {
    return (
      <>
        <div className="flex items-center gap-2">
          <button
            type="button"
            onClick={() => setWrap((w) => !w)}
            className="flex items-center gap-1 rounded border px-2 py-1 text-[11px] cursor-pointer"
            style={{
              backgroundColor: wrap ? 'rgba(56,189,248,0.12)' : 'var(--bg-elevated)',
              borderColor: 'var(--border-subtle)',
            }}
          >
            <WrapText className="h-3 w-3" /> {wrap ? 'Wrap ON' : 'No Wrap'}
          </button>
          <button
            type="button"
            onClick={() =>
              onCopy(
                tab === 'response' ? 'MCP Response' : 'Request',
                tab === 'response' ? entry.result ?? entry.error ?? '' : tab === 'raw' ? raw : requestText,
              )
            }
            className="flex items-center gap-1 text-[11px] text-sky-400 hover:underline cursor-pointer"
          >
            <Copy className="h-3 w-3" /> Copy {tab === "overview" || tab === "request" ? preview.format : tab}
          </button>
        </div>
      </>
    );
  }

  function renderUsage() {
    return (
      <>
        <span>
          Payload: <strong>{formatBytes(entry.usage?.req_bytes ?? entry.args_len ?? 0)}</strong> in /{' '}
          <strong>{formatBytes(entry.usage?.resp_bytes ?? entry.result_len ?? 0)}</strong> out
        </span>
        <span>
          Tokens:{' '}
          <strong>
            {tok.inActual ? '' : '~'}
            {formatCount(tok.inVal)}
          </strong>{' '}
          /{' '}
          <strong>
            {tok.outActual ? '' : '~'}
            {formatCount(tok.outVal)}
          </strong>
        </span>
      </>
    );
  }

  function renderCallFacts() {
    return (
      <>
        <div className="flex flex-wrap items-center gap-x-4 gap-y-1.5" style={{ color: 'var(--text-secondary)' }}>
          <span>Task <strong>{entry.task_id}</strong></span>
          <span>Model <strong>{entry.model_id || entry.usage?.model || 'unknown'}</strong></span>
          <span>{entry.descrip}</span>
          {entry.mode && <span>Mode <strong>{entry.mode}</strong></span>}
          {entry.decision && <span>Decision: <strong>{entry.decision}</strong></span>}
          <span>Exec: <strong>{entry.exec_ms ?? 0}ms</strong></span>
          <span>Gate: <strong>{entry.gate_wait_ms ?? 0}ms</strong></span>
          {renderUsage()}
        </div>
      </>
    );
  }

  function renderLocation() {
    return (
      <>
        <div
          className="flex flex-wrap items-center gap-x-4 gap-y-1 rounded-lg border px-2.5 py-1.5 font-mono-code text-[11px]"
          style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
        >
          <span className="inline-flex items-center gap-1">
            <Server className="h-3 w-3 text-sky-400" />
            Device: <strong>{entry.device || 'local'}</strong>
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
      </>
    );
  }

  function renderOverview() {
    return (
      <>
        {tab === 'overview' && (
          <div className="space-y-2.5">
            <details className="call-meta">
              <summary>{entry.descrip || 'Call details'} <span>Details</span></summary>
              {renderCallFacts()}
              {renderLocation()}
            </details>

            <div>
              <div className="mb-1 font-semibold" style={{ color: 'var(--text-muted)' }}>
                Arguments · {preview.format}
              </div>
              <RequestPreview preview={preview} wrap={wrap} compact />
            </div>

            {entry.result && (
              <div>
                <div className="mb-1 font-semibold" style={{ color: 'var(--text-muted)' }}>
                  Response ({formatBytes(entry.result_len ?? entry.result.length)})
                </div>
                <SyntaxCode text={entry.result} mode="auto" wrap={wrap} maxHeightClass="max-h-[26rem]" />
              </div>
            )}
          </div>
        )}
      </>
    );
  }

  function renderPayload() {
    return (
      <>
        {tab === 'command' && <CommandPreview command={preview.command} wrap={wrap} />}
        {tab === 'request' && (
          <RequestPreview preview={preview} wrap={wrap} />
        )}

        {tab === 'response' && (
          <SyntaxCode
            text={entry.result || entry.error || '(no response body)'}
            mode="auto"
            wrap={wrap}
            maxHeightClass="max-h-[34rem]"
          />
        )}

        {tab === 'raw' && (
          <SyntaxCode
            text={raw}
            mode="raw"
            wrap={wrap}
            maxHeightClass="max-h-[34rem]"
          />
        )}
      </>
    );
  }

  return (
    <div
      className="call-item"
    >
      {renderSummary()}

      {isOpen && (
        <div
          className="call-body space-y-3 text-xs"
          style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            {renderTabs()}

            {renderCopyControls()}
          </div>

          {entry.error && (
            <div className="rounded-lg border border-red-500/40 bg-red-500/10 p-2.5 text-red-300">
              <strong>Error:</strong> {entry.error}
              {entry.hint && <div className="mt-1 opacity-90">Hint: {entry.hint}</div>}
            </div>
          )}

          {renderOverview()}

          {renderPayload()}
        </div>
      )}
    </div>
  );
});

function sourceLabel(a: AuditEntry) {
  return a.from && a.from !== 'unknown' ? a.from : a.client_name || 'Unknown';
}

function matchesValue(filter: string, value?: string) {
  return filter === 'all' || filter === value;
}

function matchesKind(a: AuditEntry, kind: FilterKind) {
  switch (kind) {
    case 'ok': return ['allowed', 'approved'].includes(a.status);
    case 'errors': return ['error', 'timeout'].includes(a.status);
    case 'approval': return ['waiting_approval', 'approved', 'denied', 'blocked_safety', 'blocked_jail', 'blocked_readonly'].includes(a.status);
    case 'ssh': return Boolean(a.ssh_profile || a.ssh_target || (a.device && a.device !== 'local'));
    default: return true;
  }
}

function matchesQuery(a: AuditEntry, q: string) {
  return [a.tool, a.target, a.status, a.decision, a.error, a.device, a.ssh_profile,
    a.ssh_target, a.working_dir, a.session_id, a.client_name, a.from, a.task_id,
    a.model_id, a.descrip, a.paths?.join(' '), a.args].join(' ').toLowerCase().includes(q);
}

export function ActivityView({ state, onNotify, onRefresh }: ActivityViewProps) {
  const [snapshot, setSnapshot] = useState<AuditEntry[] | null>(null);
  const [limit, setLimit] = useState(50);
  const [service, setService] = useState('all');
  const [slowFirst, setSlowFirst] = useState(false);
  const [advanced, setAdvanced] = useState(false);
  const entries = snapshot ?? state.audit;
  const [perfExpanded, setPerfExpanded] = useState(false);
  const [filter, setFilter] = useState<FilterKind>('all');
  const [toolFilter, setToolFilter] = useState('all');
  const [deviceFilter, setDeviceFilter] = useState('all');
  const [sshFilter, setSshFilter] = useState('all');
  const [sessionFilter, setSessionFilter] = useState('all');
  const [projectFilter, setProjectFilter] = useState('all');
  const [query, setQuery] = useState('');
  const [openIds, setOpenIds] = useState<Set<string>>(new Set());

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
    for (const a of entries) {
      tools.add(a.tool);
      if (a.device) devices.add(a.device);
      if (a.ssh_profile) sshProfiles.add(a.ssh_profile);
      if (a.session_id) {
        sessions.set(a.session_id, `${sourceLabel(a)} · ${a.session_id.slice(-12)}`);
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
  }, [entries, state.settings.ssh_profiles, state.tools]);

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
    const matches = entries.filter((a) => {
      if (!matchesKind(a, filter)) return false;
      if (!matchesValue(service, sourceLabel(a))) return false;
      if (!matchesValue(toolFilter, a.tool)) return false;
      if (!matchesValue(deviceFilter, a.device || 'local')) return false;
      if (!matchesValue(sshFilter, a.ssh_profile)) return false;
      if (!matchesValue(sessionFilter, a.session_id)) return false;
      if (!matchesValue(projectFilter, a.working_dir)) return false;
      return !q || matchesQuery(a, q);
    });
    return slowFirst ? matches.sort((a,b) => b.ms - a.ms) : matches;
  }, [entries, service, slowFirst, filter, toolFilter, deviceFilter, sshFilter, sessionFilter, projectFilter, query]);

  function toggleOpen(entry: AuditEntry) {
    setOpenIds((prev) => {
      const next = new Set(prev);
      if (next.has(entry.id)) next.delete(entry.id);
      else next.add(entry.id);
      return next;
    });
  }

  function expandAll() {
    const visible = filtered.slice(0, limit);
    setOpenIds(new Set(visible.map((e) => e.id)));
  }

  function collapseAll() {
    setOpenIds(new Set());
  }

  async function cancelActiveExec(id?: string) {
    try {
      const res = await apiRequest<{ cancelled: number }>('/api/execs/cancel', id ? { id } : {});
      onNotify(`Cancelled ${res.cancelled} active command(s)`, 'info');
      onRefresh?.();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Cancel failed', 'error');
    }
  }

  async function copyPayload(label: string, text: string) {
    const ok = await copyToClipboard(text);
    onNotify(ok ? `${label} copied` : 'Clipboard unavailable', ok ? 'ok' : 'error');
  }

  function resetFilters() {
    setQuery(''); setService('all'); setFilter('all'); setSlowFirst(false);
    setToolFilter('all'); setSshFilter('all'); setSessionFilter('all');
    setDeviceFilter('all'); setProjectFilter('all'); setLimit(50);
  }

  async function clearHistory() {
    if (!window.confirm('Clear recent activity for everyone viewing this relay?')) return;
    try {
      await apiRequest('/api/audit/clear', {});
      setOpenIds(new Set());
      setSnapshot(null);
      onNotify('Execution history cleared', 'ok');
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Clear failed', 'error');
    }
  }

  function toolTokens(m?: ToolMetric) {
    const inCell = formatTokenCell(m?.input_tokens ?? 0, m?.actual_input_tokens ?? 0, m?.estimated_input_tokens ?? 0);
    const outCell = formatTokenCell(m?.output_tokens ?? 0, m?.actual_output_tokens ?? 0, m?.estimated_output_tokens ?? 0);
    return { inCell, outCell };
  }

  function renderToolRow(t: { name: string; description: string; mode: string }, m?: ToolMetric) {
    const {inCell,outCell}=toolTokens(m);
    const accent = toolAccent(t.name);
    return (
      <tr key={t.name}>
        <td className="py-2 pr-3">
          <span className="rounded px-1.5 py-0.5 font-mono-code font-semibold" style={{ backgroundColor: accent.bg, color: accent.fg }}>
            {t.name}
          </span>
        </td>
        <td className="py-2 pr-3 uppercase" style={{ color: 'var(--text-secondary)' }}>
          {t.mode}
        </td>
        <td className="py-2 pr-3 text-right font-mono-code tabular-nums">{m?.calls ?? 0}</td>
        <td
          className="py-2 pr-3 text-right font-mono-code tabular-nums"
          style={{ color: m?.errors ? 'var(--danger)' : undefined }}
        >
          {m?.errors ?? 0}
        </td>
        <td className="py-2 pr-3 text-right font-mono-code tabular-nums">{m ? `${m.avg_ms}ms` : '—'}</td>
        <td className="py-2 pr-3 text-right font-mono-code tabular-nums">{m ? `${m.p95_ms}ms` : '—'}</td>
        <td className="py-2 pr-3 text-right font-mono-code tabular-nums">{m ? `${m.max_ms}ms` : '—'}</td>
        <td className="py-2 pr-3 text-right font-mono-code tabular-nums">{m ? formatBytes(m.total_bytes) : '—'}</td>
        <td className="py-2 pr-3 text-right font-mono-code tabular-nums">{inCell.text}</td>
        <td className="py-2 text-right font-mono-code tabular-nums">{outCell.text}</td>
      </tr>
    );
  }

  const totalInFmt = formatTokenCell(totals.inTok, totals.actIn, totals.estIn);
  const totalOutFmt = formatTokenCell(totals.outTok, totals.actOut, totals.estOut);
  const sources = [...new Set(entries.map(sourceLabel))].sort();
  const failures = entries.filter(a => ['error', 'timeout'].includes(a.status)).length;
  const pausedIds = new Set(snapshot?.map(a=>a.id));
  const pendingCount = snapshot ? state.audit.filter(a => !pausedIds.has(a.id)).length : 0;
  const activeExecs = state.active_execs ?? [];
  const visibleEntries = filtered.slice(0, limit);
  const allExpanded = visibleEntries.length > 0 && visibleEntries.every((e) => openIds.has(e.id));

  function renderFeedHeading() {
    return (
      <>
        <div className="section-lead">
          <div>
            <h1>MCP activity</h1>
            <p>{entries.length} recent calls · {sources.length} sources · {failures} errors</p>
          </div>
          <button type="button" className="relay-button" onClick={() => setSnapshot(snapshot ? null : entries)}>
            {snapshot ? <Play size={14}/> : <Pause size={14}/>}
            {snapshot ? 'Resume feed' + (pendingCount ? ' (' + pendingCount + ' new)' : '') : 'Pause feed'}
          </button>
        </div>
      </>
    );
  }

  function renderPerformance() {
    return (
      <>
        <section
          className="rounded-xl border"
          style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
        >
          <button
            type="button"
            onClick={() => setPerfExpanded((v) => !v)}
            className="flex w-full flex-wrap items-center justify-between gap-2 px-4 py-3 text-left cursor-pointer"
          >
            <span className="flex items-center gap-2 text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
              {perfExpanded ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
              Performance by tool
            </span>
            <div className="flex flex-wrap items-center gap-3 font-mono-code text-xs tabular-nums">
              <span>Calls: <strong>{totals.calls}</strong></span>
              <span style={{ color: totals.errors ? 'var(--danger)' : 'var(--text-secondary)' }}>
                Errors: <strong>{totals.errors}</strong>
              </span>
              <span>Avg: <strong>{state.stats.avg_latency_ms}ms</strong></span>
              <span>Payload: <strong>{formatBytes(totals.bytes)}</strong></span>
              <span>
                Tokens: <strong>{formatCount(totals.inTok + totals.outTok)}</strong> ({totalInFmt.text} / {totalOutFmt.text})
              </span>
            </div>
          </button>

          {perfExpanded && (
            <div className="overflow-x-auto border-t px-4 py-3" style={{ borderColor: 'var(--border-subtle)' }}>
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
                    <th className="py-2 pr-3 text-right">Payload</th>
                    <th className="py-2 pr-3 text-right">In Tok</th>
                    <th className="py-2 text-right">Out Tok</th>
                  </tr>
                </thead>
                <tbody className="divide-y" style={{ borderColor: 'var(--border-subtle)' }}>
                  {state.tools.map((t) => renderToolRow(t, state.tool_metrics.find((x) => x.name === t.name)))}
                </tbody>
              </table>
            </div>
          )}
        </section>
      </>
    );
  }

  function renderSearch() {
    return (
      <>
        <div className="activity-search" data-open={advanced}>
          <label><Search size={16}/><input type="search" value={query} aria-label="Search activity"
            onChange={e => setQuery(e.target.value)} placeholder="Search activity…" /></label>
          <select aria-label="Filter source" data-filtered={service !== "all"} value={service} onChange={e => setService(e.target.value)}>
            <option value="all">All sources</option>
            {sources.map(name => <option key={name} value={name}>{name}</option>)}
          </select>
          <select aria-label="Sort calls" data-filtered={slowFirst} value={slowFirst ? 'slow' : 'new'} onChange={e=>setSlowFirst(e.target.value==='slow')}>
            <option value="new">Newest first</option><option value="slow">Slowest first</option>
          </select>
          <button className="relay-button" aria-expanded={advanced} onClick={()=>setAdvanced(!advanced)}>
            <SlidersHorizontal size={14}/> Filters { [toolFilter, deviceFilter, sshFilter, sessionFilter, projectFilter].filter(x=>x!=='all').length || '' }
          </button>
          <button className="relay-button" onClick={resetFilters} title="Reset all filters"><RotateCcw size={14}/> Reset</button>
        </div>
        <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
          <div className="segmented">
            {(['all', 'ok', 'errors', 'approval', 'ssh'] as FilterKind[]).map((f) => (
              <button
                key={f}
                type="button"
                onClick={() => setFilter(f)}
                aria-pressed={filter === f}
              >
                {f === 'errors' ? 'Errors (' + failures + ')' : f === 'ssh' ? 'SSH' : f}
              </button>
            ))}
            <span className="ml-1 font-mono-code text-xs tabular-nums" style={{ color: 'var(--text-muted)' }}>
              {filtered.length} / {entries.length}
            </span>
          </div>

          <div className="bulk-actions flex flex-wrap items-center gap-1.5">
            <button
              type="button"
              disabled={visibleEntries.length === 0 || allExpanded}
              onClick={expandAll}
              className="flex items-center gap-1 rounded-lg border px-2.5 py-1.5 text-xs font-medium hover:opacity-85 disabled:opacity-40 cursor-pointer"
              style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
            >
              <ChevronsUpDown className="h-3.5 w-3.5" /> Expand All
            </button>
            <button
              type="button"
              disabled={openIds.size === 0}
              onClick={collapseAll}
              className="flex items-center gap-1 rounded-lg border px-2.5 py-1.5 text-xs font-medium hover:opacity-85 disabled:opacity-40 cursor-pointer"
              style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
            >
              <ChevronsDownUp className="h-3.5 w-3.5" /> Collapse All
            </button>
            <button
              type="button"
              onClick={() => void clearHistory()}
              className="flex items-center gap-1 rounded-lg border px-2.5 py-1.5 text-xs hover:opacity-85 cursor-pointer"
              style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
            >
              <Trash2 className="h-3.5 w-3.5" /> Clear
            </button>
          </div>
        </div>
      </>
    );
  }

  function renderEntries() {
    return (
      <>
        <div className="call-list">
          {filtered.length === 0 ? (
            <div className="py-8 text-center text-sm" style={{ color: 'var(--text-muted)' }}>
              {entries.length ? 'No matching calls.' : 'Waiting for the first tool call.'}
              {entries.length > 0 && <button className="ml-2 underline" onClick={resetFilters}>Reset filters</button>}
            </div>
          ) : (
            visibleEntries.map((summary) => (
              <ActivityRow
                key={summary.id + (openIds.has(summary.id) ? ':open' : ':closed')}
                summary={summary}
                isOpen={openIds.has(summary.id)}
                onToggle={toggleOpen}
                onCopy={(label, text) => void copyPayload(label, text)}
              />
            ))
          )}
        </div>
        {filtered.length > limit && <button className="relay-button mx-auto mt-3" onClick={()=>setLimit(limit+50)}>Show more · {filtered.length-limit} remaining</button>}
      </>
    );
  }

  return (
    <div className="space-y-4">
      {renderFeedHeading()}
      {activeExecs.length > 0 && (
        <section
          className="rounded-xl border p-3.5"
          style={{ backgroundColor: 'rgba(56,189,248,0.08)', borderColor: 'rgba(56,189,248,0.35)' }}
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="flex items-center gap-2 text-xs font-semibold text-sky-300">
              <Activity className="h-4 w-4 animate-pulse" />
              {activeExecs.length} In-Flight Command Execution(s)
            </span>
            <button
              type="button"
              onClick={() => void cancelActiveExec()}
              className="flex items-center gap-1 rounded-lg border border-red-500/40 bg-red-500/15 px-2.5 py-1 text-xs font-semibold text-red-300 hover:bg-red-500/25 cursor-pointer"
            >
              <Square className="h-3 w-3" /> Cancel All
            </button>
          </div>
          <div className="mt-2 space-y-1.5">
            {activeExecs.map((ex) => (
              <div
                key={ex.id}
                className="flex items-center justify-between gap-2 rounded-lg border px-2.5 py-1.5 font-mono-code text-xs"
                style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
              >
                <div className="flex min-w-0 items-center gap-2">
                  <span className="rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-300">{ex.target}</span>
                  {ex.elevated && (
                    <span className="rounded bg-amber-500/20 px-1.5 py-0.5 text-[10px] font-bold text-amber-300">
                      SUDO
                    </span>
                  )}
                  <span className="truncate">{ex.command}</span>
                </div>
                <button
                  type="button"
                  onClick={() => void cancelActiveExec(ex.id)}
                  className="shrink-0 rounded border border-red-500/40 px-2 py-0.5 text-[11px] text-red-300 hover:bg-red-500/20 cursor-pointer"
                >
                  Cancel
                </button>
              </div>
            ))}
          </div>
        </section>
      )}

      <section
        className="feed rounded-xl border p-4"
        style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
      >
        {renderSearch()}

        {advanced && <div className="mb-3 grid grid-cols-1 gap-2 sm:grid-cols-2 lg:grid-cols-5">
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

        </div>}
        {renderEntries()}
      </section>
      {renderPerformance()}
    </div>
  );
}
