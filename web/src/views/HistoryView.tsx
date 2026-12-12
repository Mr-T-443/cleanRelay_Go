import { useCallback, useEffect, useRef, useState } from 'react';
import {
  CaseSensitive,
  Copy,
  Download,
  FileJson,
  FolderOpen,
  History,
  MessageSquare,
  RefreshCw,
  Regex,
  Search,
  ShieldAlert,
  WrapText,
  X,
} from 'lucide-react';
import { SyntaxCode } from '../components/SyntaxCode';
import { apiRequest, copyToClipboard, formatBytes, formatCount, getAdminSecret, prettyJSON } from '../lib/api';
import type {
  DashboardState,
  HistoryEntryRecord,
  HistoryEntrySummary,
  HistoryInboxRecord,
  HistorySession,
} from '../types/api';

interface HistoryViewProps {
  state: DashboardState;
  onNotify: (msg: string, tone?: 'info' | 'ok' | 'error') => void;
}

type HistorySection = 'calls' | 'inbox';

function toolAccent(tool: string): { bg: string; fg: string } {
  switch (tool) {
    case 'read':
    case 'search':
      return { bg: 'rgba(56,189,248,0.14)', fg: '#38bdf8' };
    case 'write':
    case 'manage':
      return { bg: 'rgba(245,158,11,0.16)', fg: '#fbbf24' };
    case 'exec':
    case 'batch':
      return { bg: 'rgba(168,85,247,0.16)', fg: '#c084fc' };
    default:
      return { bg: 'rgba(148,163,184,0.16)', fg: '#cbd5e1' };
  }
}

function formatTS(raw: string): string {
  if (!raw) return '—';
  const d = new Date(raw);
  if (Number.isNaN(d.getTime())) return raw;
  return d.toLocaleString(undefined, {
    month: 'short',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
  });
}

export function HistoryView({ state, onNotify }: HistoryViewProps) {
  const [section, setSection] = useState<HistorySection>('calls');
  const [query, setQuery] = useState('');
  const [useRegex, setUseRegex] = useState(false);
  const [caseSensitive, setCaseSensitive] = useState(false);
  const [toolFilter, setToolFilter] = useState('');
  const [targetFilter, setTargetFilter] = useState('');
  const [sessionFilter, setSessionFilter] = useState('');
  const [errorsOnly, setErrorsOnly] = useState(false);

  const [sessions, setSessions] = useState<HistorySession[]>([]);
  const [entries, setEntries] = useState<HistoryEntrySummary[]>([]);
  const [selected, setSelected] = useState<HistoryEntryRecord | null>(null);
  const [loadingDetail, setLoadingDetail] = useState(false);
  const [loading, setLoading] = useState(false);
  const [wrap, setWrap] = useState(true);
  const [newEntriesCount, setNewEntriesCount] = useState(0);

  const [inboxQuery, setInboxQuery] = useState('');
  const [inboxStatus, setInboxStatus] = useState('');
  const [inboxItems, setInboxItems] = useState<HistoryInboxRecord[]>([]);

  const liveTotalRef = useRef<number>(state.history_stats?.total_entries ?? 0);
  const lastLoadedTotalRef = useRef<number>(state.history_stats?.total_entries ?? 0);
  liveTotalRef.current = state.history_stats?.total_entries ?? 0;

  const loadHistory = useCallback(async () => {
    setLoading(true);
    try {
      const qs = new URLSearchParams({
        limit: '120',
        session_id: sessionFilter,
        tool: toolFilter,
        target: targetFilter,
        errors_only: errorsOnly ? '1' : '0',
      });
      if (query.trim()) {
        qs.set('q', query.trim());
        if (useRegex) qs.set('regex', '1');
        if (caseSensitive) qs.set('case_sensitive', '1');
      }
      const endpoint = query.trim() ? `/api/history/search?${qs.toString()}` : `/api/history/recent?${qs.toString()}`;
      const [sessRes, entryRes] = await Promise.all([
        apiRequest<{ sessions: HistorySession[] }>('/api/history/sessions?limit=50'),
        apiRequest<{ entries: HistoryEntrySummary[] }>(endpoint),
      ]);
      setSessions(sessRes.sessions ?? []);
      setEntries(entryRes.entries ?? []);
      lastLoadedTotalRef.current = liveTotalRef.current;
      setNewEntriesCount(0);
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Failed to load history', 'error');
    } finally {
      setLoading(false);
    }
  }, [caseSensitive, errorsOnly, onNotify, query, sessionFilter, targetFilter, toolFilter, useRegex]);

  const loadInboxHistory = useCallback(async () => {
    setLoading(true);
    try {
      const qs = new URLSearchParams({ limit: '120' });
      if (inboxStatus) qs.set('status', inboxStatus);
      if (inboxQuery.trim()) qs.set('q', inboxQuery.trim());
      const res = await apiRequest<{ messages: HistoryInboxRecord[] }>(`/api/history/inbox?${qs.toString()}`);
      setInboxItems(res.messages ?? []);
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Failed to load guidance history', 'error');
    } finally {
      setLoading(false);
    }
  }, [inboxQuery, inboxStatus, onNotify]);

  useEffect(() => {
    if (section === 'calls') void loadHistory();
    else void loadInboxHistory();
  }, [loadHistory, loadInboxHistory, section]);

  useEffect(() => {
    const liveTotal = state.history_stats?.total_entries ?? 0;
    if (liveTotal > lastLoadedTotalRef.current) {
      setNewEntriesCount(liveTotal - lastLoadedTotalRef.current);
    }
  }, [state.history_stats?.total_entries]);

  async function openEntry(id: number) {
    setLoadingDetail(true);
    try {
      const res = await apiRequest<{ entry: HistoryEntryRecord }>(`/api/history/entry/${id}`);
      setSelected(res.entry);
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Failed to read entry', 'error');
    } finally {
      setLoadingDetail(false);
    }
  }

  async function exportJSONL() {
    try {
      const qs = new URLSearchParams({
        limit: '2000',
        session_id: sessionFilter,
        tool: toolFilter,
        target: targetFilter,
        errors_only: errorsOnly ? '1' : '0',
      });
      const res = await fetch(`/api/history/export?${qs.toString()}`, {
        headers: { 'X-Web2Pc-Admin': getAdminSecret() },
      });
      if (!res.ok) throw new Error(`${res.status} ${res.statusText}`);
      const blob = await res.blob();
      const url = URL.createObjectURL(blob);
      const a = document.createElement('a');
      a.href = url;
      a.download = `cleanrelay-history-${new Date().toISOString().slice(0, 10)}.jsonl`;
      a.click();
      URL.revokeObjectURL(url);
      onNotify('Exported filtered history as JSONL', 'ok');
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Export failed', 'error');
    }
  }

  async function handleCopy(label: string, text: string) {
    const ok = await copyToClipboard(text);
    onNotify(ok ? `${label} copied` : 'Clipboard unavailable', ok ? 'ok' : 'error');
  }

  const stats = state.history_stats;

  if (stats && !stats.enabled) {
    return (
      <section
        className="rounded-xl border p-8 text-center text-sm"
        style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)', color: 'var(--text-muted)' }}
      >
        Persistent JSONL history is disabled in configuration. Set <span className="font-mono-code">[history] enabled = true</span> in
        config.ini to enable recording.
      </section>
    );
  }

  const targetChoices = ['local', ...(state.settings.ssh_profiles ?? []).map((p) => p.name)];
  const activeFilters = Boolean(query || toolFilter || targetFilter || sessionFilter || errorsOnly);

  return (
    <div className="space-y-4">
      {/* Storage Overview Header */}
      <section
        className="rounded-xl border p-4"
        style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
      >
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2.5">
            <div className="flex h-9 w-9 items-center justify-center rounded-lg bg-sky-500/15 text-sky-400">
              <FileJson className="h-4.5 w-4.5" />
            </div>
            <div>
              <div className="flex items-center gap-2">
                <h2 className="text-sm font-semibold">Persistent History</h2>
                <span className="rounded-full bg-emerald-500/15 px-2 py-0.5 font-mono-code text-[10px] font-bold uppercase text-emerald-400">
                  JSONL Append-Only
                </span>
                {(stats?.write_errors ?? 0) > 0 && (
                  <span className="rounded-full bg-red-500/20 px-2 py-0.5 font-mono-code text-[10px] font-bold text-red-300">
                    {stats?.write_errors} write err
                  </span>
                )}
              </div>
              {stats?.db_path && (
                <button
                  type="button"
                  onClick={() => void handleCopy('History directory path', stats.db_path)}
                  className="mt-0.5 inline-flex items-center gap-1 font-mono-code text-[11px] hover:text-sky-400 cursor-pointer"
                  style={{ color: 'var(--text-muted)' }}
                  title="Copy JSONL directory path (searchable via rg/grep)"
                >
                  <FolderOpen className="h-3 w-3" /> {stats.db_path} <Copy className="h-2.5 w-2.5" />
                </button>
              )}
            </div>
          </div>

          <div className="grid grid-cols-2 gap-2 font-mono-code text-xs tabular-nums sm:grid-cols-5">
            <div className="rounded-lg border px-2.5 py-1.5" style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}>
              <div className="text-[10px] uppercase" style={{ color: 'var(--text-muted)' }}>Calls</div>
              <div className="font-bold">{formatCount(stats?.total_entries ?? 0)}</div>
            </div>
            <div className="rounded-lg border px-2.5 py-1.5" style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}>
              <div className="text-[10px] uppercase" style={{ color: 'var(--text-muted)' }}>Sessions</div>
              <div className="font-bold">{stats?.total_sessions ?? 0}</div>
            </div>
            <div className="rounded-lg border px-2.5 py-1.5" style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}>
              <div className="text-[10px] uppercase" style={{ color: 'var(--text-muted)' }}>Errors</div>
              <div className="font-bold" style={{ color: (stats?.error_entries ?? 0) > 0 ? 'var(--danger)' : 'var(--ok)' }}>
                {stats?.error_entries ?? 0}
              </div>
            </div>
            <div className="rounded-lg border px-2.5 py-1.5" style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}>
              <div className="text-[10px] uppercase" style={{ color: 'var(--text-muted)' }}>Segments</div>
              <div className="font-bold">{stats?.segment_files ?? 0}</div>
            </div>
            <div className="rounded-lg border px-2.5 py-1.5" style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}>
              <div className="text-[10px] uppercase" style={{ color: 'var(--text-muted)' }}>Disk</div>
              <div className="font-bold">{formatBytes(stats?.db_bytes ?? 0)}</div>
            </div>
          </div>
        </div>

        {/* Section Tabs */}
        <div className="mt-3.5 flex flex-wrap items-center justify-between gap-2 border-t pt-3" style={{ borderColor: 'var(--border-subtle)' }}>
          <div className="flex items-center gap-1.5">
            <button
              type="button"
              onClick={() => setSection('calls')}
              className="flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-semibold cursor-pointer"
              style={{
                backgroundColor: section === 'calls' ? 'rgba(56,189,248,0.14)' : 'var(--bg-elevated)',
                borderColor: section === 'calls' ? 'var(--accent)' : 'var(--border-subtle)',
                color: section === 'calls' ? 'var(--accent)' : 'var(--text-secondary)',
              }}
            >
              <History className="h-3.5 w-3.5" /> Tool Calls ({stats?.total_entries ?? entries.length})
            </button>
            <button
              type="button"
              onClick={() => setSection('inbox')}
              className="flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-semibold cursor-pointer"
              style={{
                backgroundColor: section === 'inbox' ? 'rgba(56,189,248,0.14)' : 'var(--bg-elevated)',
                borderColor: section === 'inbox' ? 'var(--accent)' : 'var(--border-subtle)',
                color: section === 'inbox' ? 'var(--accent)' : 'var(--text-secondary)',
              }}
            >
              <MessageSquare className="h-3.5 w-3.5" /> Guidance &amp; Acks ({stats?.inbox_messages ?? inboxItems.length})
            </button>
          </div>

          <div className="flex items-center gap-2">
            {section === 'calls' && newEntriesCount > 0 && (
              <button
                type="button"
                onClick={() => void loadHistory()}
                className="rounded-lg border border-sky-500/40 bg-sky-500/15 px-2.5 py-1.5 text-xs font-semibold text-sky-300 hover:bg-sky-500/25 cursor-pointer"
              >
                +{newEntriesCount} new · Load
              </button>
            )}
            <button
              type="button"
              onClick={() => void (section === 'calls' ? loadHistory() : loadInboxHistory())}
              className="flex items-center gap-1.5 rounded-lg border px-2.5 py-1.5 text-xs font-medium cursor-pointer"
              style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
            >
              <RefreshCw className={`h-3.5 w-3.5 ${loading ? 'animate-spin' : ''}`} /> Refresh
            </button>
            {section === 'calls' && (
              <button
                type="button"
                onClick={() => void exportJSONL()}
                className="flex items-center gap-1.5 rounded-lg border px-2.5 py-1.5 text-xs font-medium cursor-pointer"
                style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-strong)' }}
              >
                <Download className="h-3.5 w-3.5" /> Export JSONL
              </button>
            )}
          </div>
        </div>
      </section>

      {section === 'calls' && (
        <>
          {/* Search & Filter Bar */}
          <section
            className="rounded-xl border p-3.5"
            style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
          >
            <div className="flex flex-wrap items-center gap-2">
              <div className="relative min-w-[240px] flex-1">
                <Search className="pointer-events-none absolute top-2.5 left-3 h-3.5 w-3.5" style={{ color: 'var(--text-muted)' }} />
                <input
                  value={query}
                  onChange={(e) => setQuery(e.target.value)}
                  onKeyDown={(e) => {
                    if (e.key === 'Enter') void loadHistory();
                  }}
                  placeholder={useRegex ? 'Regex search across args, output, errors...' : 'Search JSONL history (multi-term, args, output, errors)...'}
                  className="w-full rounded-lg border py-1.5 pr-3 pl-8 font-mono-code text-xs"
                  style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
                />
              </div>

              <button
                type="button"
                onClick={() => setUseRegex((v) => !v)}
                className="flex items-center gap-1 rounded-lg border px-2.5 py-1.5 text-xs font-medium cursor-pointer"
                style={{
                  backgroundColor: useRegex ? 'rgba(56,189,248,0.16)' : 'var(--bg-elevated)',
                  borderColor: useRegex ? 'var(--accent)' : 'var(--border-subtle)',
                  color: useRegex ? 'var(--accent)' : 'var(--text-secondary)',
                }}
                title="Toggle regular expression search"
              >
                <Regex className="h-3.5 w-3.5" /> Regex
              </button>

              <button
                type="button"
                onClick={() => setCaseSensitive((v) => !v)}
                className="flex items-center gap-1 rounded-lg border px-2.5 py-1.5 text-xs font-medium cursor-pointer"
                style={{
                  backgroundColor: caseSensitive ? 'rgba(56,189,248,0.16)' : 'var(--bg-elevated)',
                  borderColor: caseSensitive ? 'var(--accent)' : 'var(--border-subtle)',
                  color: caseSensitive ? 'var(--accent)' : 'var(--text-secondary)',
                }}
                title="Toggle case sensitivity"
              >
                <CaseSensitive className="h-3.5 w-3.5" /> Case
              </button>

              <button
                type="button"
                onClick={() => setErrorsOnly((v) => !v)}
                className="flex items-center gap-1 rounded-lg border px-2.5 py-1.5 text-xs font-medium cursor-pointer"
                style={{
                  backgroundColor: errorsOnly ? 'rgba(239,68,68,0.16)' : 'var(--bg-elevated)',
                  borderColor: errorsOnly ? 'rgba(239,68,68,0.5)' : 'var(--border-subtle)',
                  color: errorsOnly ? '#f87171' : 'var(--text-secondary)',
                }}
              >
                <ShieldAlert className="h-3.5 w-3.5" /> Errors Only
              </button>

              <select
                value={toolFilter}
                onChange={(e) => setToolFilter(e.target.value)}
                className="rounded-lg border px-2.5 py-1.5 text-xs"
                style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
              >
                <option value="">All Tools</option>
                {['batch', 'exec', 'manage', 'read', 'search', 'write'].map((t) => (
                  <option key={t} value={t}>
                    {t}
                  </option>
                ))}
              </select>

              <select
                value={targetFilter}
                onChange={(e) => setTargetFilter(e.target.value)}
                className="rounded-lg border px-2.5 py-1.5 text-xs"
                style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
              >
                <option value="">All Targets</option>
                {targetChoices.map((t) => (
                  <option key={t} value={t}>
                    {t}
                  </option>
                ))}
              </select>

              <select
                value={sessionFilter}
                onChange={(e) => setSessionFilter(e.target.value)}
                className="max-w-[180px] rounded-lg border px-2.5 py-1.5 font-mono-code text-xs"
                style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
              >
                <option value="">All Sessions ({sessions.length})</option>
                {sessions.map((s) => (
                  <option key={s.session_id} value={s.session_id}>
                    {(s.client_name || s.session_id).slice(0, 18)} ({s.call_count})
                  </option>
                ))}
              </select>

              {activeFilters && (
                <button
                  type="button"
                  onClick={() => {
                    setQuery('');
                    setToolFilter('');
                    setTargetFilter('');
                    setSessionFilter('');
                    setErrorsOnly(false);
                    setUseRegex(false);
                    setCaseSensitive(false);
                  }}
                  className="rounded-lg border px-2.5 py-1.5 text-xs text-slate-300 hover:opacity-85 cursor-pointer"
                  style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
                >
                  Reset
                </button>
              )}
            </div>
          </section>

          {/* Master-Detail Grid */}
          <div className="grid grid-cols-1 gap-4 xl:grid-cols-12">
            <section
              className="flex flex-col rounded-xl border xl:col-span-5"
              style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
            >
              <div
                className="flex items-center justify-between border-b px-4 py-2.5 text-xs"
                style={{ borderColor: 'var(--border-subtle)', color: 'var(--text-muted)' }}
              >
                <span className="font-semibold uppercase tracking-wider">
                  Results ({entries.length})
                </span>
                {loading && <span className="text-sky-400">Searching…</span>}
              </div>

              <div className="max-h-[68vh] divide-y overflow-y-auto" style={{ borderColor: 'var(--border-subtle)' }}>
                {entries.length === 0 ? (
                  <div className="p-8 text-center text-xs" style={{ color: 'var(--text-muted)' }}>
                    No history records match your current query.
                  </div>
                ) : (
                  entries.map((e) => {
                    const isSelected = selected?.id === e.id;
                    const accent = toolAccent(e.tool_name);
                    return (
                      <button
                        key={e.id}
                        type="button"
                        onClick={() => void openEntry(e.id)}
                        className="w-full px-3.5 py-2.5 text-left text-xs transition-colors cursor-pointer"
                        style={{
                          backgroundColor: isSelected ? 'rgba(56,189,248,0.11)' : 'transparent',
                          borderLeft: isSelected ? '3px solid var(--accent)' : '3px solid transparent',
                        }}
                      >
                        <div className="flex flex-wrap items-center justify-between gap-1.5">
                          <div className="flex flex-wrap items-center gap-1.5">
                            <span className="font-mono-code text-[10px]" style={{ color: 'var(--text-muted)' }}>
                              #{e.id}
                            </span>
                            <span
                              className="rounded px-1.5 py-0.5 font-mono-code text-[10px] font-bold"
                              style={{ backgroundColor: accent.bg, color: accent.fg }}
                            >
                              {e.tool_name}
                            </span>
                            <span
                              className="rounded px-1.5 py-0.5 font-mono-code text-[10px]"
                              style={{ backgroundColor: 'var(--bg-elevated)', color: 'var(--text-secondary)' }}
                            >
                              {e.target}
                            </span>
                            {e.is_error && (
                              <span className="rounded bg-red-500/20 px-1.5 py-0.5 text-[10px] font-bold uppercase text-red-300">
                                {e.error_code || 'ERR'}
                              </span>
                            )}
                            {e.elevated && (
                              <span className="rounded bg-amber-500/20 px-1 py-0.5 text-[10px] font-bold text-amber-300">
                                SUDO
                              </span>
                            )}
                            {e.cache_hit && (
                              <span className="rounded bg-teal-500/20 px-1 py-0.5 text-[10px] font-bold text-teal-300">
                                HIT
                              </span>
                            )}
                          </div>
                          <span className="font-mono-code text-[10px] tabular-nums" style={{ color: 'var(--text-muted)' }}>
                            {e.duration_ms}ms
                          </span>
                        </div>

                        <div className="mt-1 truncate font-mono-code text-[11px]" style={{ color: 'var(--text-secondary)' }}>
                          {e.arguments_json}
                        </div>
                        {e.snippet && (
                          <div className="mt-1 line-clamp-2 font-mono-code text-[11px]" style={{ color: 'var(--text-muted)' }}>
                            {e.snippet}
                          </div>
                        )}
                        <div className="mt-1 font-mono-code text-[10px]" style={{ color: 'var(--text-muted)' }}>
                          {formatTS(e.timestamp_utc)}
                        </div>
                      </button>
                    );
                  })
                )}
              </div>
            </section>

            {/* Detail Inspector */}
            <section
              className="rounded-xl border p-4 xl:col-span-7"
              style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
            >
              {!selected ? (
                <div className="flex h-full min-h-[340px] flex-col items-center justify-center text-center">
                  <FileJson className="mb-2 h-8 w-8" style={{ color: 'var(--text-muted)' }} />
                  <div className="text-sm font-medium">Select an entry to inspect</div>
                  <p className="mt-1 max-w-sm text-xs" style={{ color: 'var(--text-muted)' }}>
                    Click any call on the left to view full redacted arguments, response payload, status/decision metadata,
                    and copyable JSON.
                  </p>
                </div>
              ) : (
                <div className="space-y-3.5">
                  <div className="flex flex-wrap items-start justify-between gap-2 border-b pb-3" style={{ borderColor: 'var(--border-subtle)' }}>
                    <div>
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="font-mono-code text-sm font-bold text-sky-400">#{selected.id}</span>
                        <span className="rounded bg-sky-500/15 px-2 py-0.5 font-mono-code text-xs font-bold text-sky-300">
                          {selected.tool_name}
                        </span>
                        <span className="rounded bg-slate-500/20 px-2 py-0.5 font-mono-code text-xs">
                          {selected.target}
                        </span>
                        <span
                          className={`rounded px-2 py-0.5 text-[10px] font-bold uppercase ${
                            selected.is_error ? 'bg-red-500/20 text-red-300' : 'bg-emerald-500/15 text-emerald-400'
                          }`}
                        >
                          {selected.status || (selected.is_error ? 'error' : 'ok')}
                        </span>
                        {selected.decision && (
                          <span className="rounded bg-indigo-500/15 px-2 py-0.5 font-mono-code text-[10px] text-indigo-300">
                            {selected.decision}
                          </span>
                        )}
                        {selected.error_code && (
                          <span className="rounded bg-red-500/20 px-2 py-0.5 font-mono-code text-[10px] font-bold text-red-300">
                            {selected.error_code}
                          </span>
                        )}
                      </div>
                      <div className="mt-1.5 flex flex-wrap items-center gap-x-3 gap-y-1 font-mono-code text-[11px]" style={{ color: 'var(--text-muted)' }}>
                        <span>{formatTS(selected.timestamp_utc)}</span>
                        <span>{selected.duration_ms}ms</span>
                        <span>session: {selected.session_id}</span>
                        {selected.working_dir && <span>cwd: {selected.working_dir}</span>}
                      </div>
                    </div>

                    <div className="flex items-center gap-1.5">
                      <button
                        type="button"
                        onClick={() => setWrap((w) => !w)}
                        className="flex items-center gap-1 rounded-lg border px-2 py-1 text-[11px] cursor-pointer"
                        style={{
                          backgroundColor: wrap ? 'rgba(56,189,248,0.12)' : 'var(--bg-elevated)',
                          borderColor: 'var(--border-subtle)',
                        }}
                      >
                        <WrapText className="h-3 w-3" /> Wrap
                      </button>
                      <button
                        type="button"
                        onClick={() => void handleCopy('Full JSONL entry', JSON.stringify(selected, null, 2))}
                        className="flex items-center gap-1 rounded-lg border px-2 py-1 text-[11px] cursor-pointer"
                        style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
                      >
                        <Copy className="h-3 w-3" /> JSON
                      </button>
                      <button
                        type="button"
                        onClick={() => setSelected(null)}
                        className="rounded-lg p-1 hover:bg-slate-500/20 cursor-pointer"
                        aria-label="Close detail"
                      >
                        <X className="h-4 w-4" />
                      </button>
                    </div>
                  </div>

                  {loadingDetail && (
                    <div className="text-xs text-sky-400">Loading full record…</div>
                  )}

                  <div>
                    <div className="mb-1.5 flex items-center justify-between text-[11px] font-semibold uppercase" style={{ color: 'var(--text-muted)' }}>
                      <span>Arguments</span>
                      <button
                        type="button"
                        onClick={() => void handleCopy('Arguments', prettyJSON(selected.arguments_json))}
                        className="inline-flex items-center gap-1 text-sky-400 hover:underline cursor-pointer"
                      >
                        <Copy className="h-3 w-3" /> Copy
                      </button>
                    </div>
                    <SyntaxCode text={prettyJSON(selected.arguments_json)} mode="json" wrap={wrap} maxHeightClass="max-h-56" />
                  </div>

                  <div>
                    <div className="mb-1.5 flex items-center justify-between text-[11px] font-semibold uppercase" style={{ color: 'var(--text-muted)' }}>
                      <span>Response / Output ({formatBytes(selected.output_text.length)})</span>
                      <button
                        type="button"
                        onClick={() => void handleCopy('Output', selected.output_text)}
                        className="inline-flex items-center gap-1 text-sky-400 hover:underline cursor-pointer"
                      >
                        <Copy className="h-3 w-3" /> Copy
                      </button>
                    </div>
                    <SyntaxCode
                      text={selected.output_text || '(empty output)'}
                      mode="auto"
                      wrap={wrap}
                      maxHeightClass="max-h-[38vh]"
                    />
                  </div>
                </div>
              )}
            </section>
          </div>
        </>
      )}

      {section === 'inbox' && (
        <section
          className="rounded-xl border p-4 space-y-3"
          style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
        >
          <div className="flex flex-wrap items-center gap-2">
            <div className="relative min-w-[220px] flex-1">
              <Search className="pointer-events-none absolute top-2.5 left-3 h-3.5 w-3.5" style={{ color: 'var(--text-muted)' }} />
              <input
                value={inboxQuery}
                onChange={(e) => setInboxQuery(e.target.value)}
                placeholder="Search persisted guidance messages & ack notes..."
                className="w-full rounded-lg border py-1.5 pr-3 pl-8 text-xs"
                style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
              />
            </div>
            <select
              value={inboxStatus}
              onChange={(e) => setInboxStatus(e.target.value)}
              className="rounded-lg border px-2.5 py-1.5 text-xs"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
            >
              <option value="">All Statuses</option>
              <option value="pending">Pending</option>
              <option value="delivered">Delivered</option>
              <option value="acknowledged">Acknowledged</option>
            </select>
          </div>

          {inboxItems.length === 0 ? (
            <div className="py-10 text-center text-xs" style={{ color: 'var(--text-muted)' }}>
              No persisted live guidance messages match this filter.
            </div>
          ) : (
            <div className="space-y-2">
              {inboxItems.map((m) => (
                <div
                  key={m.id}
                  className="rounded-lg border p-3 text-xs"
                  style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span className="font-mono-code font-bold text-sky-400">{m.id}</span>
                      <span className="rounded bg-slate-500/20 px-1.5 py-0.5 text-[10px] uppercase">{m.category}</span>
                      <span
                        className={`rounded px-1.5 py-0.5 text-[10px] font-bold uppercase ${
                          m.status === 'acknowledged'
                            ? 'bg-emerald-500/15 text-emerald-400'
                            : m.status === 'delivered'
                              ? 'bg-sky-500/15 text-sky-300'
                              : 'bg-amber-500/20 text-amber-300'
                        }`}
                      >
                        {m.status}
                      </span>
                      {m.priority === 'high' && (
                        <span className="rounded bg-amber-500/20 px-1.5 py-0.5 text-[10px] font-bold text-amber-300">
                          HIGH
                        </span>
                      )}
                    </div>
                    <span className="font-mono-code text-[11px]" style={{ color: 'var(--text-muted)' }}>
                      Queued {m.created_at}
                      {m.delivered_at ? ` · Sent ${m.delivered_at}` : ''}
                      {m.delivered_tool ? ` (${m.delivered_tool})` : ''}
                      {m.acknowledged_at ? ` · Ack ${m.acknowledged_at}` : ''}
                    </span>
                  </div>
                  <div className="mt-2 whitespace-pre-wrap text-sm">{m.text}</div>
                  {m.ack_note && (
                    <div className="mt-1.5 font-mono-code text-[11px] text-emerald-400">Ack: {m.ack_note}</div>
                  )}
                </div>
              ))}
            </div>
          )}
        </section>
      )}
    </div>
  );
}
